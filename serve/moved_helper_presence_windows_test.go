//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// movedHelperLog collects the runtime's log lines for one test.
type movedHelperLog struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (l *movedHelperLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (l *movedHelperLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.String()
}

func captureMovedHelperLog(t *testing.T) *movedHelperLog {
	t.Helper()
	lines := &movedHelperLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(lines, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return lines
}

// movedHelperRun is an enrolled agent app whose helper program lives in the
// installation's tools folder, served on a real listener.
type movedHelperRun struct {
	run      *selfRegisteredRun
	program  string
	endpoint string
	host     *applicationsHost
	exe      string
	// firstKey is the moved key the first update recorded.
	firstKey string
	// partnerProgram is the file the partner process runs from.
	partnerProgram string
	// later moves the message store's clock forward.
	later *atomic.Int64
}

func newMovedHelperRun(t *testing.T) *movedHelperRun {
	t.Helper()
	_, user, _ := movedInstall(t)
	// The installer's tools folder is machine owned: the runtime's held
	// image lets the package move the running file aside.
	restore := oasetup.HeldImageMachineOwned
	oasetup.HeldImageMachineOwned = func(*os.File, string) error { return nil }
	t.Cleanup(func() { oasetup.HeldImageMachineOwned = restore })
	program := filepath.Join(user, "provider.exe")
	run, _ := messages1608FixtureImage(t, program)
	return movedHelperServe(t, run, program)
}

// movedHelperServe serves run's directory on a real listener for the helper
// at program.
func movedHelperServe(t *testing.T, run *selfRegisteredRun, program string) *movedHelperRun {
	t.Helper()
	id, err := applicationToken()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := mustProviderEndpoint(t, "oa-test-moved-helper-"+strings.ToLower(id[:16]))
	host, err := listenApplications(endpoint, run.d, run.f.a.rights.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	later := new(atomic.Int64)
	host.messages, err = openMessageStore(run.state, func() time.Time { return time.Now().Add(time.Duration(later.Load())) })
	if err != nil {
		t.Fatal(err)
	}
	host.messageRights = run.f.a.rights
	ctx, cancel := context.WithCancel(run.ctx)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		host.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	exe := testProgram(t)
	return &movedHelperRun{run: run, program: program, endpoint: endpoint, host: host, exe: exe, later: later}
}

// update replaces the helper program the way an integration package does
// while no runtime runs: the running file is moved aside and the new image is
// written at its place. The next start re-keys the enrollment.
func (m *movedHelperRun) update(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(m.program)
	if err != nil {
		t.Fatal(err)
	}
	aside := m.program + ".aside"
	if err := movedHelperRename(t, m.program, aside); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.program, append(data, " updated"...), 0o700); err != nil {
		t.Fatal(err)
	}
	user := filepath.Dir(m.program)
	move, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	m.run.d.repairMovedEnrollments(m.run.ctx, move, func(err error) { t.Log(err) })
	if mark := agentMoveMark(t, m.run, "native-agent"); mark.Agent == nil || mark.Agent.MovedKey == "" {
		t.Fatalf("the update did not carry the enrollment: %+v", mark)
	} else if m.firstKey == "" {
		m.firstKey = mark.Agent.MovedKey
	}
	return aside
}

// helper starts a process from the file at program and returns its clients.
func (m *movedHelperRun) helper(t *testing.T, program string) (*wire.ApplicationsClient, *msg.MessagesClient) {
	t.Helper()
	bridge := messagesReceiverBridge(t, program, m.endpoint)
	return wire.NewApplicationsClient(bridge), msg.NewMessagesClient(bridge)
}

func movedHelperAnnounce(apps *wire.ApplicationsClient, contexts ...string) (wire.ApplicationChange, error) {
	presence := wire.ApplicationPresence{Application: "native-agent", LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}}
	for _, c := range contexts {
		presence.Contexts = append(presence.Contexts, wire.ApplicationContext{Name: c})
	}
	return apps.Announce(presence)
}

func movedHelperOpen(t *testing.T, apps *wire.ApplicationsClient, messages *msg.MessagesClient, context string) (string, msg.Outcome) {
	t.Helper()
	change, err := movedHelperAnnounce(apps, context)
	if err != nil {
		t.Fatal(err)
	}
	if change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("announce %s: %+v", context, change)
	}
	opened, err := messages.InboxOpen(change.Instance, context, "")
	if err != nil {
		t.Fatal(err)
	}
	return change.Instance, opened.Outcome
}

// A helper started before its program was replaced keeps its chat: it
// announces and opens its inbox at the next runtime, and the successor
// started from the new image takes the chat over.
func TestHelperMovedWithoutRuntimeKeepsItsChat(t *testing.T) {
	lines := captureMovedHelperLog(t)
	m := newMovedHelperRun(t)
	oldApps, oldMessages := m.helper(t, m.program)
	aside := m.update(t)
	instance, outcome := movedHelperOpen(t, oldApps, oldMessages, "chat-one")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	if !strings.Contains(lines.String(), "presence: a moved helper keeps its presence until its successor takes over") || !strings.Contains(lines.String(), filepath.Base(aside)) {
		t.Fatalf("no keep line naming the moved path: %s", lines.String())
	}
	newApps, newMessages := m.helper(t, m.program)
	if _, outcome := movedHelperOpen(t, newApps, newMessages, "chat-one"); outcome != msg.OutcomeOpened {
		t.Fatalf("the successor's inbox: %v", outcome)
	}
	if !strings.Contains(lines.String(), "presence: the successor took over from the moved helper") || !strings.Contains(lines.String(), "served=") {
		t.Fatalf("no takeover line: %s", lines.String())
	}
	if again, err := oldMessages.InboxOpen(instance, "chat-one", ""); err == nil && again.Outcome == msg.OutcomeOpened {
		t.Fatal("the moved helper took its chat back from the successor")
	}
}

// A moved helper that withdraws its last presence before any successor
// came logs that it ended without one, with how long it was served.
func TestMovedHelperEndingAloneIsLogged(t *testing.T) {
	lines := captureMovedHelperLog(t)
	m := newMovedHelperRun(t)
	oldApps, oldMessages := m.helper(t, m.program)
	m.update(t)
	instance, outcome := movedHelperOpen(t, oldApps, oldMessages, "chat-one")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	if strings.Contains(lines.String(), "without a successor") {
		t.Fatalf("an ending was logged while the helper serves: %s", lines.String())
	}
	if retired, err := oldApps.Withdraw("native-agent", instance); err != nil || retired.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("withdraw: %+v %v", retired, err)
	}
	if !strings.Contains(lines.String(), "presence: the moved helper ended without a successor") || !strings.Contains(lines.String(), "served=") {
		t.Fatalf("no ending line: %s", lines.String())
	}
}

// A process started from the moved file after the update is an ordinary
// program: the app's presence is refused to it.
func TestProcessStartedFromMovedFileIsOrdinary(t *testing.T) {
	m := newMovedHelperRun(t)
	aside := m.update(t)
	apps, _ := m.helper(t, aside)
	change, err := movedHelperAnnounce(apps, "chat-one")
	if err != nil {
		t.Fatal(err)
	}
	if change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a process started from the moved file after the update announced as the app")
	}
}

// Another file at the app's place, which the enrollment does not continue
// with, leaves the moved helper parked.
func TestMovedHelperStaysParkedBeforeAnotherMaker(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, _ := m.helper(t, m.program)
	m.update(t)
	data, err := os.ReadFile(m.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(m.program); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.program, append(data, " another maker"...), 0o700); err != nil {
		t.Fatal(err)
	}
	change, err := movedHelperAnnounce(apps, "chat-one")
	if err != nil {
		t.Fatal(err)
	}
	if change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("the moved helper announced before another maker's file")
	}
}

// Turning the app off ends the moved helper's lease in the same edit.
func TestTurnOffEndsMovedHelperLease(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	m.update(t)
	instance, outcome := movedHelperOpen(t, apps, messages, "chat-one")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	agent1478Set(t, m.run, "native-agent", agentMoveMark(t, m.run, "native-agent").RegistrationRevision, false)
	m.run.d.mu.Lock()
	_, kept := m.run.d.instances[instance]
	m.run.d.mu.Unlock()
	if kept {
		t.Fatal("the moved helper's lease outlived the turn off")
	}
	if change, err := movedHelperAnnounce(apps, "chat-one"); err != nil || change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatalf("the moved helper announced after the turn off: %+v %v", change, err)
	}
}

// A successor's new chat ends nothing: the moved helper keeps its own.
func TestNewSuccessorChatEndsNoMovedLease(t *testing.T) {
	m := newMovedHelperRun(t)
	oldApps, oldMessages := m.helper(t, m.program)
	m.update(t)
	instance, outcome := movedHelperOpen(t, oldApps, oldMessages, "chat-one")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	newApps, newMessages := m.helper(t, m.program)
	if _, outcome := movedHelperOpen(t, newApps, newMessages, "chat-two"); outcome != msg.OutcomeOpened {
		t.Fatalf("the successor's new chat: %v", outcome)
	}
	if again, err := oldMessages.InboxOpen(instance, "chat-one", ""); err != nil || again.Outcome != msg.OutcomeOpened {
		t.Fatalf("the successor's new chat ended the moved helper's: %+v %v", again, err)
	}
}

// A second update while the runtime runs keeps an admitted moved helper.
func TestSecondUpdateKeepsAdmittedMovedHelper(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	aside := m.update(t)
	_, outcome := movedHelperOpen(t, apps, messages, "chat-one")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	// The first successor image is moved aside in its turn and a newer one
	// is placed; the enrollment follows it.
	data, err := os.ReadFile(m.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, m.program, aside+"2"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.program, append(data, " again"...), 0o700); err != nil {
		t.Fatal(err)
	}
	move, ok := (&runtimeProviders{installation: filepath.Join(filepath.Dir(m.program), oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	m.run.d.repairMovedEnrollments(m.run.ctx, move, func(err error) { t.Log(err) })
	// The changed image ends the instance's inbox admission; the helper
	// announces again, as it does after any update, and keeps its chat.
	if mark := agentMoveMark(t, m.run, "native-agent"); mark.Agent.MovedKey == m.firstKey {
		t.Fatal("the second update did not re-key the enrollment")
	}
	if _, outcome := movedHelperOpen(t, apps, messages, "chat-one"); outcome != msg.OutcomeOpened {
		t.Fatalf("the admitted moved helper lost its chat at the second update: %v", outcome)
	}
}

// movedHelperRename moves a running program aside as the package does. A
// scanner that opened the fresh file without delete sharing makes the rename
// fail with a sharing violation until it closes; the rename is retried until
// the test's context ends.
func movedHelperRename(t *testing.T, from, to string) error {
	t.Helper()
	for {
		err := os.Rename(from, to)
		if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
			return err
		}
		if t.Context().Err() != nil {
			return err
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// movedHelperPartner registers and enrolls a second agent app, lets the two
// apps message each other, and opens its chat from a real process.
func (m *movedHelperRun) partner(t *testing.T, contextName string) (*msg.MessagesClient, string) {
	t.Helper()
	run := m.run
	raw, err := os.ReadFile(m.exe)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "partner.exe")
	if err := os.WriteFile(other, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	m.partnerProgram = identity.NormalizeSubjectProgram(other)
	agent1478Register(t, run, "partner", identity.NormalizeSubjectProgram(other))
	agent1478Set(t, run, "partner", "", true)
	answer(t, run.f, agent1478Question(t, run, "partner").ID, "keep")
	agent1478Wait(t, run, "partner", "enrolled")
	policy := run.f.a.rights
	if err := policy.policy.RegisterAction(ActionApplicationMessage); err != nil {
		t.Fatal(err)
	}
	for _, rule := range []struct{ program, to string }{{identity.NormalizeSubjectProgram(m.program), "partner"}, {identity.NormalizeSubjectProgram(other), "native-agent"}} {
		if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: rule.program}, ActionApplicationMessage, "app:"+rule.to, true); err != nil {
			t.Fatal(err)
		}
	}
	bridge := messagesReceiverBridge(t, other, m.endpoint)
	apps, messages := wire.NewApplicationsClient(bridge), msg.NewMessagesClient(bridge)
	change, err := apps.Announce(wire.ApplicationPresence{Application: "partner", LeaseMs: 60000, Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: contextName}}})
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("partner announce: %+v %v", change, err)
	}
	if opened, err := messages.InboxOpen(change.Instance, contextName, ""); err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatalf("partner inbox: %+v %v", opened, err)
	}
	return messages, change.Instance
}

// The admitted moved helper passes messages on the chat it holds: it reads a
// question that waited, replies, and sends. On a chat it does not hold the
// same calls are refused.
func TestMovedHelperSendsWaitsAndReplies(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	partner, partnerInstance := m.partner(t, "ctx")
	m.update(t)
	instance, outcome := movedHelperOpen(t, apps, messages, "ctx")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	expires := testWaitDeadline(t).UnixMilli()
	question := msg.SendRequest{To: "app:native-agent", Context: "ctx", Kind: msg.KindQuestion, Subject: "Question", Body: "a question that waited", IdempotencyKey: "moved-question", ExpiresUnixMs: expires, AnswerByUnixMs: expires}
	asked, err := partner.Send(partnerInstance, "ctx", question)
	if err != nil || asked.Outcome != msg.OutcomeSent {
		t.Fatalf("partner question: %+v %v", asked, err)
	}
	page, err := messages.Wait(instance, "ctx", msg.ViewBody, "", "", 1000)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].Body != question.Body {
		t.Fatalf("the moved helper's wait: %+v %v", page, err)
	}
	reply := msg.SendRequest{To: "app:partner", Context: "ctx", Kind: msg.KindReply, Subject: "Reply", Body: "the moved helper's reply", IdempotencyKey: "moved-reply", ReplyTo: asked.MessageID, ExpiresUnixMs: expires}
	if replied, err := messages.Send(instance, "ctx", reply); err != nil || replied.Outcome != msg.OutcomeSent {
		t.Fatalf("the moved helper's reply: %+v %v", replied, err)
	}
	note := msg.SendRequest{To: "app:partner", Context: "ctx", Kind: msg.KindNote, Body: "the moved helper's note", IdempotencyKey: "moved-note", ExpiresUnixMs: expires}
	if sent, err := messages.Send(instance, "ctx", note); err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatalf("the moved helper's send: %+v %v", sent, err)
	}
	other := note
	other.IdempotencyKey, other.Context = "moved-other", "ctx-two"
	if sent, err := messages.Send(instance, "ctx-two", other); err == nil && sent.Outcome == msg.OutcomeSent {
		t.Fatal("the moved helper sent on a chat it does not hold")
	}
	if page, err := messages.Wait(instance, "ctx-two", msg.ViewBody, "", "", 0); err == nil && page.Outcome == msg.OutcomePage && len(page.Messages) != 0 {
		t.Fatal("the moved helper read a chat it does not hold")
	}
}

// The moved helper's admission serves only its own presence. An agent
// capture for any other decision, such as a kept app's edit consent, finds
// the moved file, which no enrollment admits.
func TestMovedHelperGetsNoAdmissionOutsideItsPresence(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	m.update(t)
	if _, outcome := movedHelperOpen(t, apps, messages, "chat-one"); outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	d := m.run.d
	d.mu.Lock()
	row := d.nativeInboxes.rows["native-agent\x00chat-one"]
	d.mu.Unlock()
	if row == nil {
		t.Fatal("no row for the moved helper's chat")
	}
	peer, err := row.pin.Peer()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := d.captureApplicationAgent(m.run.ctx, peer, "native-agent"); ok {
		t.Fatal("an agent capture outside presence admitted the moved helper as its app")
	}
	if _, ok, err := d.captureApplicationAgent(movedHelperPresence(m.run.ctx), peer, "native-agent"); err != nil || !ok {
		t.Fatalf("the moved helper's own presence lost its admission: %v %v", ok, err)
	}
}

// The moment of placement is bound when it is first read. A later change of
// the placed file's times moves its change time on; a process started from
// the moved file after that is still refused.
func TestMovedPlacementStaysBoundAfterItsTimesChange(t *testing.T) {
	m := newMovedHelperRun(t)
	apps, messages := m.helper(t, m.program)
	aside := m.update(t)
	if _, outcome := movedHelperOpen(t, apps, messages, "chat-one"); outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	late, _ := m.helper(t, aside)
	now := time.Now()
	if err := os.Chtimes(m.program, now, now); err != nil {
		t.Fatal(err)
	}
	change, err := movedHelperAnnounce(late, "chat-two")
	if err != nil {
		t.Fatal(err)
	}
	if change.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a process started from the moved file after the update announced as the app once the placed file's times changed")
	}
}

// A parked helper that retries logs its refusal once per cause.
func TestMovedHelperRefusalLogsOncePerCause(t *testing.T) {
	lines := captureMovedHelperLog(t)
	m := newMovedHelperRun(t)
	aside := m.update(t)
	apps, _ := m.helper(t, aside)
	for range 3 {
		if change, err := movedHelperAnnounce(apps, "chat-one"); err != nil || change.Outcome == wire.ApplicationOutcomeApplied {
			t.Fatalf("a process started from the moved file announced: %+v %v", change, err)
		}
	}
	text := lines.String()
	for _, line := range []string{"presence: a moved helper is refused: the process started after the app's new image was placed", "presence: announce refused: "} {
		if n := strings.Count(text, line); n != 1 {
			t.Fatalf("%q logged %d times:\n%s", line, n, text)
		}
	}
	if !strings.Contains(text, "placed=") || !strings.Contains(text, "started=") {
		t.Fatalf("the start-time refusal names no times:\n%s", text)
	}
}

// A successor whose open of the moved helper's chat is refused leaves the
// chat with the moved helper: its row stays and its wait still answers.
func TestRefusedSuccessorLeavesTheMovedHelpersChat(t *testing.T) {
	m := newMovedHelperRun(t)
	oldApps, oldMessages := m.helper(t, m.program)
	m.update(t)
	instance, outcome := movedHelperOpen(t, oldApps, oldMessages, "chat-one")
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	newApps, newMessages := m.helper(t, m.program)
	// The successor's presence does not declare chat-one: its open is refused.
	change, err := movedHelperAnnounce(newApps, "chat-two")
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the successor's announce: %+v %v", change, err)
	}
	if opened, err := newMessages.InboxOpen(change.Instance, "chat-one", ""); err == nil && opened.Outcome == msg.OutcomeOpened {
		t.Fatal("the successor opened a chat its presence does not declare")
	}
	d := m.run.d
	d.mu.Lock()
	row := d.nativeInboxes.rows["native-agent\x00chat-one"]
	held := row != nil && row.instance == instance
	d.mu.Unlock()
	if !held {
		t.Fatal("the refused successor took the chat from the moved helper")
	}
	if page, err := oldMessages.Wait(instance, "chat-one", msg.ViewBody, "", "", 0); err != nil || page.Outcome != msg.OutcomePage {
		t.Fatalf("the moved helper's wait after the refused successor: %+v %v", page, err)
	}
}

// A call from the app's own registered program is answered from the held
// view: it takes no lock and reads no app records.
func TestRegisteredProgramCallReadsNoAppRecords(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	d, b, app := registrationDuringAdoption(t)
	b.current.Store(&hostBindingPublication{})
	if got := d.register(ctx, app, wire.ApplicationDescriptor{Name: "editor", Program: app.Program, Title: "Editor"}); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(got)
	}
	peer, _ := nativeSelfPeer(t)
	locked := func(context.Context) error {
		t.Fatal("a call from the registered program took the directory lock")
		return nil
	}
	if _, moved, err := d.movedHelperSubjectLock(ctx, peer, rights.Subject{Account: d.owner, Program: app.Program}, "editor", locked); moved || err != nil {
		t.Fatalf("the registered program counted as a moved helper: %v", err)
	}
}
