//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// liveReplace is an enrolled app whose helper holds a chat while the runtime
// runs, with a partner app that sends to that chat.
type liveReplace struct {
	m        *movedHelperRun
	chat     string
	instance string
	partner  *msg.MessagesClient
	from     string
	asked    atomic.Int32
	helper   struct {
		apps     func() (string, msg.Outcome)
		client   *wire.ApplicationsClient
		messages *msg.MessagesClient
	}
}

func newLiveReplace(t *testing.T) *liveReplace {
	t.Helper()
	return newLiveReplaceOn(t, newMovedHelperRun(t))
}

// newLiveReplaceOn opens the helper's chat on m.
func newLiveReplaceOn(t *testing.T, m *movedHelperRun) *liveReplace {
	t.Helper()
	l := &liveReplace{m: m, chat: "chat-live-replace"}
	l.m.run.f.a.rights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		l.asked.Add(1)
		return "pending"
	}
	apps, messages := l.m.helper(t, l.m.program)
	l.helper.client, l.helper.messages = apps, messages
	l.helper.apps = func() (string, msg.Outcome) { return movedHelperOpen(t, apps, messages, l.chat) }
	l.partner, l.from = l.m.partner(t, l.chat)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the helper's inbox: %v", outcome)
	}
	l.instance = instance
	return l
}

// moveAside moves the running helper's file away as the package does first;
// no file stands at the place until place runs. The runtime's enrollment
// pass runs in between.
func (l *liveReplace) moveAside(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(l.m.program)
	if err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, l.m.program, l.m.program+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := l.m.run.d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	return data
}

// replace puts data at the helper's place as a package does: the new file is
// written beside it, the running file is moved aside and the new one is
// renamed into the place, with no enrollment follow in between.
func (l *liveReplace) replace(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(l.m.program+".new", data, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, l.m.program, l.m.program+".aside"); err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, l.m.program+".new", l.m.program); err != nil {
		t.Fatal(err)
	}
}

// place writes the new image at the place and lets the enrollment follow it.
func (l *liveReplace) place(t *testing.T, data []byte) {
	t.Helper()
	if err := os.WriteFile(l.m.program, append(data, " updated"...), 0o700); err != nil {
		t.Fatal(err)
	}
	move, ok := (&runtimeProviders{installation: filepath.Join(filepath.Dir(l.m.program), oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	l.m.run.d.repairMovedEnrollments(l.m.run.ctx, move, func(err error) { t.Log(err) })
}

func (l *liveReplace) send(t *testing.T, key string) string {
	t.Helper()
	expires := time.Now().Add(exampleMessageLifetime).UnixMilli()
	return l.sendBy(t, key, expires, expires)
}

// sendBy sends a question with its own answer_by and expiry and returns
// its message ID.
func (l *liveReplace) sendBy(t *testing.T, key string, answerBy, expires int64) string {
	t.Helper()
	q := msg.SendRequest{To: "app:native-agent", Context: l.chat, Kind: msg.KindQuestion, Subject: "Question", Body: "waits for the open chat", IdempotencyKey: key, ExpiresUnixMs: expires, AnswerByUnixMs: answerBy}
	sent, err := l.partner.Send(l.from, l.chat, q)
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatalf("partner question: %+v %v", sent, err)
	}
	return sent.MessageID
}

// awaitEnded waits until the message is undelivered or its task ended, and
// returns its record and state.
func (l *liveReplace) awaitEnded(t *testing.T, id string) (*messageRecord, messageState) {
	t.Helper()
	var record *messageRecord
	var state messageState
	store := l.m.host.messages
	eventuallyInTest(t, "the waiting question's end", func() bool {
		store.progress.publish(true, false)
		r, key, err := store.readByID(t.Context(), id)
		if err != nil || r == nil {
			return false
		}
		s, err := store.currentState(t.Context(), key, r)
		if err != nil || r.Delivery == nil && !messageTerminal(s.TaskState) {
			return false
		}
		record, state = r, s
		return true
	})
	return record, state
}

// readmitFinds re-admits the helper from the placed file and reads its chat:
// the question is not delivered as open and nobody was asked. A question
// that failed may be listed with its failed state.
func (l *liveReplace) readmitFinds(t *testing.T, data []byte) {
	t.Helper()
	l.place(t, data)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Messages {
		if m.Header.TaskState == nil || *m.Header.TaskState != msg.TaskStateFailed {
			t.Fatalf("the moved helper's wait after the question ended: %+v", page)
		}
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times", n)
	}
}

// A question waits while its receiver's enrollment follows a replaced file.
// Its answer_by passes meanwhile: the question ends then, and the helper
// that re-admits later does not get it.
func TestLiveReplaceAnswerByEndsFollowingQuestion(t *testing.T) {
	l := newLiveReplace(t)
	now := time.Now()
	id := l.sendBy(t, "answer-by-question", now.Add(time.Hour).UnixMilli(), now.Add(3*time.Hour).UnixMilli())
	data := l.moveAside(t)
	l.m.later.Store(int64(2 * time.Hour))
	if _, state := l.awaitEnded(t, id); state.TaskState != msg.TaskStateFailed {
		t.Fatalf("the question past its answer_by ended as %+v", state)
	}
	l.readmitFinds(t, data)
}

// The app is turned off while a question waits for its enrollment to
// follow a replaced file: the question ends as its receiver removed.
func TestLiveReplaceTurnOffRefusesFollowingQuestion(t *testing.T) {
	l := newLiveReplace(t)
	id := l.send(t, "turn-off-question")
	l.moveAside(t)
	agent1478Set(t, l.m.run, "native-agent", agentMoveMark(t, l.m.run, "native-agent").RegistrationRevision, false)
	if record, _ := l.awaitEnded(t, id); record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonReceiverRemoved {
		t.Fatalf("the question of an app turned off ended as %+v", record.Delivery)
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times", n)
	}
}

// The sender's permission is taken back while its question waits for the
// receiver's enrollment to follow: the question is refused, and the helper
// that re-admits does not get it.
func TestLiveReplaceRevokedPermissionRefusesFollowingQuestion(t *testing.T) {
	l := newLiveReplace(t)
	id := l.send(t, "revoked-question")
	data := l.moveAside(t)
	policy := l.m.run.f.a.rights
	if err := policy.policy.Set(rights.Subject{Account: policy.owner, Program: l.m.partnerProgram}, ActionApplicationMessage, "app:native-agent", false); err != nil {
		t.Fatal(err)
	}
	if record, _ := l.awaitEnded(t, id); record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonRefused {
		t.Fatalf("the question whose permission was taken back ended as %+v", record.Delivery)
	}
	l.readmitFinds(t, data)
}

// The package moves the helper's file aside and places a new one while the
// runtime runs while a message waits unread in the chat the helper holds. The chat
// is reconnecting meanwhile: nobody is asked and nothing is started. The
// helper re-admits as the moved helper and reads the message once.
func TestLiveReplaceKeepsOpenChat(t *testing.T) {
	l := newLiveReplace(t)
	l.send(t, "live-replace-question")
	data := l.moveAside(t)
	d := l.m.run.d
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat whose helper runs counts as closed while no file stands at its place")
	}
	if live, why := d.messageReceiverLive(t.Context(), "native-agent", l.chat); live || why != "receiver_lapsed" {
		t.Fatalf("the sender reads %v %q for the reconnecting chat", live, why)
	}
	l.place(t, data)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].IdempotencyKey != "live-replace-question" {
		t.Fatalf("the moved helper's wait: %+v %v", page, err)
	}
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the re-admitted helper's chat still reconnects")
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat its helper held throughout", n)
	}
}

// The helper of an open chat re-admits from its moved file after the
// enrollment followed the placed one, and then hands its connection to a
// successor: it withdraws its presence and keeps running as the relay. The
// chat is moving: it stays held by the running helper until the successor
// opens it, the waiting question waits meanwhile, and the successor reads it.
func TestLiveReplaceHelperHandingOverKeepsTheChat(t *testing.T) {
	l := newLiveReplace(t)
	id := l.send(t, "handing-over")
	d := l.m.run.d
	data := l.moveAside(t)
	l.place(t, data)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat its helper opened again still reconnects")
	}
	withdrawn, err := l.helper.client.Withdraw("native-agent", instance)
	if err != nil || withdrawn.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("the handing helper's withdraw: %+v %v", withdrawn, err)
	}
	if live, _ := d.messageReceiverLive(t.Context(), "native-agent", l.chat); live {
		t.Fatal("the withdrawn inbox still reads live")
	}
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat of a helper that withdrew while it runs its replaced file counts as closed")
	}
	r, key, err := l.m.host.messages.readByID(t.Context(), id)
	if err != nil || r == nil {
		t.Fatalf("the sent question: %v", err)
	}
	if err := l.m.host.progressMessageStartSettled(t.Context(), key, r); err != nil && !errors.Is(err, errMessageChatHeld) {
		t.Fatal(err)
	}
	if r, _, err := l.m.host.messages.readByID(t.Context(), id); err != nil || r == nil || r.Delivery != nil || r.Start != nil {
		t.Fatalf("the question of a moving chat was decided: %+v %v", r, err)
	}
	apps, messages := l.m.helper(t, l.m.program)
	next, outcome := movedHelperOpen(t, apps, messages, l.chat)
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the successor's inbox: %v", outcome)
	}
	page, err := messages.Wait(next, l.chat, msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].IdempotencyKey != "handing-over" {
		t.Fatalf("the successor's wait: %+v %v", page, err)
	}
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat the successor read still reconnects")
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat that moved to the successor", n)
	}
}

// The app is turned off while a message waits for its chat and its helper
// keeps running: the message is refused at once. Turning the app on again
// makes the helper a candidate: the chat waits for it, nobody is asked, and
// the helper re-admits and finds nothing.
func TestTurnOnWaitingChatWaitsForReconnect(t *testing.T) {
	l := newLiveReplace(t)
	run, d := l.m.run, l.m.run.d
	l.send(t, "turn-on-question")
	agent1478Set(t, run, "native-agent", agentMoveMark(t, run, "native-agent").RegistrationRevision, false)
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the helper of an app turned off withholds a start")
	}
	agent1478Set(t, run, "native-agent", agentMoveMark(t, run, "native-agent").RegistrationRevision, true)
	answer(t, run.f, agent1478Question(t, run, "native-agent").ID, "keep")
	agent1478Wait(t, run, "native-agent", "enrolled")
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat of an app turned on again counts as closed while its helper runs")
	}
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the helper's inbox after the turn on: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil || page.Outcome != msg.OutcomePage || len(page.Messages) != 0 {
		t.Fatalf("the helper's wait after the turn on: %+v %v", page, err)
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat whose helper came back", n)
	}
}

// Turning the app off while its helper reconnects ends the helper as a
// candidate at once: the chat counts as closed.
func TestTurnOffEndsReconnectingHelper(t *testing.T) {
	l := newLiveReplace(t)
	l.moveAside(t)
	d := l.m.run.d
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat whose helper runs counts as closed while no file stands at its place")
	}
	agent1478Set(t, l.m.run, "native-agent", agentMoveMark(t, l.m.run, "native-agent").RegistrationRevision, false)
	if chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the helper of an app turned off still withholds a start")
	}
}

// The package moves the helper's file aside and writes the new one at once,
// and the runtime's enrollment pass runs before the runtime carries the
// enrollment to the new file. The image at the place is then not yet the
// app's: the chat reconnects, nobody is asked, and once the enrollment is
// carried the helper re-admits and reads the waiting message once.
func TestLiveReplacePlacedBeforeCarryKeepsOpenChat(t *testing.T) {
	l := newLiveReplace(t)
	l.send(t, "placed-before-carry")
	data, err := os.ReadFile(l.m.program)
	if err != nil {
		t.Fatal(err)
	}
	l.replace(t, append(data, " updated"...))
	d := l.m.run.d
	if err := d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat whose helper runs counts as closed while its new file waits for the enrollment")
	}
	l.place(t, data)
	instance, outcome := l.helper.apps()
	if outcome != msg.OutcomeOpened {
		t.Fatalf("the moved helper's inbox: %v", outcome)
	}
	page, err := l.helper.messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) != 1 || page.Messages[0].IdempotencyKey != "placed-before-carry" {
		t.Fatalf("the moved helper's wait: %+v %v", page, err)
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat its helper held throughout", n)
	}
}

// installedLiveReplace is a live replace whose app is enrolled by its
// install "A" from an integration folder; it returns that folder and the
// helper's original bytes.
func installedLiveReplace(t *testing.T) (*liveReplace, string, []byte) {
	t.Helper()
	self := testProgram(t)
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	folder := filepath.Join(root, "native-agent")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(folder, "native-agent.exe")
	if err := os.WriteFile(program, append(data, t.Name()...), 0o700); err != nil {
		t.Fatal(err)
	}
	machineRoot, accountRoot, check, placement, held := oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot, integrationMachineCheck, machinePlacementCheck, oasetup.HeldImageMachineOwned
	t.Cleanup(func() {
		oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot, integrationMachineCheck, machinePlacementCheck, oasetup.HeldImageMachineOwned = machineRoot, accountRoot, check, placement, held
	})
	// The temporary root stands for the administrator-only folder.
	oasetup.IntegrationMachineRoot, oasetup.IntegrationAccountRoot = func() string { return root }, func() string { return "" }
	integrationMachineCheck = func(string) error { return nil }
	machinePlacementCheck = func(string) error { return nil }
	oasetup.HeldImageMachineOwned = func(*os.File, string) error { return nil }
	run := agent1478Fixture(t)
	original := run.d.decide
	run.d.decide = func(ctx context.Context, s rights.Subject, a, r string) (bool, error) {
		if a == ActionApplicationAnnounce {
			return true, nil
		}
		return original(ctx, s, a, r)
	}
	t.Cleanup(run.d.closeNativeInboxes)
	agent1478Register(t, run, "native-agent", identity.NormalizeSubjectProgram(program))
	run.d.agentImage = nil
	writeConnectJSON(t, folder, machineInstall(run, "A"))
	if got := run.d.enrollInstall(run.ctx, "native-agent", "A", ""); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("install: %+v", got)
	}
	return newLiveReplaceOn(t, movedHelperServe(t, run, program)), folder, data
}

// An app enrolled by its install is reinstalled while its helper holds a
// chat: connect.json names a new install and a new file stands at the
// helper's place. The enrollment pass ends, and the app's discovery that a
// moved connect.json asks for follows it and records the new install.
func TestLiveReplaceReinstallRechecksBeforeWaiting(t *testing.T) {
	l, folder, data := installedLiveReplace(t)
	run := l.m.run
	writeConnectJSON(t, folder, machineInstall(run, "B"))
	l.replace(t, append(data, " reinstalled"...))
	if err := run.d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventuallyInTest(t, "the reinstall's discovery", func() bool {
		run.d.mu.Lock()
		defer run.d.mu.Unlock()
		m := run.d.unconfirmed["native-agent"]
		return m.Agent != nil && m.Agent.basis() == agentBasisInstall && m.Agent.Install == "B"
	})
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the reinstall asked %d times", n)
	}
}

// liveReplaceClock moves l's directory clock by hand.
func liveReplaceClock(l *liveReplace) *atomic.Int64 {
	offset := new(atomic.Int64)
	setDirectoryClock(l.m.run.d, func() time.Time { return time.Now().Add(time.Duration(offset.Load())) })
	return offset
}

// settleAt moves the clock by step and runs the bound check.
func (l *liveReplace) settleAt(t *testing.T, clock *atomic.Int64, step time.Duration) {
	t.Helper()
	clock.Add(int64(step))
	l.m.run.d.settleReconnectAtBound(t.Context())
}

// A placed file that never registers keeps the chat with its running
// helper, however long the file waits: no bound ends the wait, nothing is
// started for the chat and nobody is asked. The waiting message stays
// undelivered until the chat opens again.
func TestLiveReplaceUnregisteredFileKeepsTheChat(t *testing.T) {
	l := newLiveReplace(t)
	id := l.send(t, "unregistered-file")
	d := l.m.run.d
	clock := liveReplaceClock(l)
	data, err := os.ReadFile(l.m.program)
	if err != nil {
		t.Fatal(err)
	}
	l.replace(t, append(data, " updated"...))
	if err := d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the chat does not wait for its running helper")
	}
	l.settleAt(t, clock, 10*reconnectBound)
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("a bound ended the chat while its helper runs")
	}
	r, key, err := l.m.host.messages.readByID(t.Context(), id)
	if err != nil || r == nil {
		t.Fatalf("the sent question: %v", err)
	}
	if err := l.m.host.progressMessageStartSettled(t.Context(), key, r); err != nil && !errors.Is(err, errMessageChatHeld) {
		t.Fatal(err)
	}
	if r, _, err := l.m.host.messages.readByID(t.Context(), id); err != nil || r == nil || r.Delivery != nil {
		t.Fatalf("the question of a held chat was decided: %+v %v", r, err)
	}
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times for a chat its helper holds", n)
	}
}

// The enrollment follows a first update, and a second file is placed
// while the helper reconnects. The helper's admission answers the second
// file as not known yet, and the helper waits for its follow again.
func TestLiveReplaceSecondUpdateWaitsAgain(t *testing.T) {
	l := newLiveReplace(t)
	d := l.m.run.d
	clock := liveReplaceClock(l)
	data, err := os.ReadFile(l.m.program)
	if err != nil {
		t.Fatal(err)
	}
	l.replace(t, append(data, " first"...))
	if err := d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.place(t, data)
	l.settleAt(t, clock, reconnectBound*3/4)
	if err := os.WriteFile(l.m.program+".second", append(data, " second"...), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, l.m.program, l.m.program+".first"); err != nil {
		t.Fatal(err)
	}
	if err := movedHelperRename(t, l.m.program+".second", l.m.program); err != nil {
		t.Fatal(err)
	}
	if _, outcome := l.helper.apps(); outcome == msg.OutcomeOpened {
		t.Fatal("the helper opened its chat on a file the enrollment has not followed")
	}
	l.settleAt(t, clock, reconnectBound*3/4)
	if !chatReconnects(t, d, "native-agent", l.chat) {
		t.Fatal("the bound of the first follow ended the wait for the second")
	}
}

// The registration of an update finds the app's enrollment changed after
// it read the app's entry: it decides nothing about the new file and ends
// the chats that waited for it, with that reason.
func TestLiveReplaceChangedEnrollmentEndsWaitingChat(t *testing.T) {
	lines := captureMovedHelperLog(t)
	var once sync.Once
	run, root := discoverAgentHelpers(t, func(run *unsignedRun, helper string) {
		once.Do(func() { agent1478Attach(t, run.selfRegisteredRun) })
	})
	helper, chat := updateOpenCodeHelper, "chat-changed-enrollment"
	endpoint := serveAgentHelpers(t, run)
	program := placeAgentHelper(t, root, helper, "")
	running := startAgentHelper(t, endpoint, program)
	if got := running.registerSelf(t); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("the helper did not register its file: %+v", got)
	}
	agent1478Set(t, run.selfRegisteredRun, helper, "", true)
	answer(t, run.f, agent1478Question(t, run.selfRegisteredRun, helper).ID, "keep")
	agent1478Wait(t, run.selfRegisteredRun, helper, "enrolled")
	run.d.connectRules = run.f.a.rights
	openChatAnnounces(run.d)
	running.holdChat(t, helper, chat)
	replaceAgentHelper(t, root, helper, " updated")
	if err := run.d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !chatReconnects(t, run.d, helper, chat) {
		t.Fatal("the chat of the running helper does not wait for the follow of the new file")
	}
	saved := registrationEntryRead
	t.Cleanup(func() { registrationEntryRead = saved })
	registrationEntryRead = func(name string, before *movedAgentEntry) {
		if name == helper {
			before.binding = "another binding"
		}
	}
	if got := startAgentHelper(t, endpoint, program).registerSelf(t); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("the new image did not register: %+v", got)
	}
	if chatReconnects(t, run.d, helper, chat) {
		t.Fatal("the chat still waits after the registration decided nothing")
	}
	if !strings.Contains(lines.String(), "its app's enrollment changed during the update") {
		t.Fatalf("the chat's end names no reason: %s", lines.String())
	}
}

// A reinstall that does not connect the app, as connect.json naming another
// account does, ends the chat that waited for it with that cause.
func TestLiveReplaceUnconnectedReinstallEndsChat(t *testing.T) {
	lines := captureMovedHelperLog(t)
	l, folder, data := installedLiveReplace(t)
	writeConnectJSON(t, folder, map[string]any{"format": 3, "install": "B", "installed_by": "S-1-5-21-0-0-0-1"})
	l.replace(t, append(data, " reinstalled"...))
	if err := l.m.run.d.awaitNativeInboxEnrollment(t.Context()); err != nil {
		t.Fatal(err)
	}
	eventuallyInTest(t, "the chat's end", func() bool {
		return !chatReconnects(t, l.m.run.d, "native-agent", l.chat)
	})
	if !strings.Contains(lines.String(), "its app was reinstalled and the new install does not connect it") {
		t.Fatalf("the chat's end names no cause: %s", lines.String())
	}
}
