//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-facade/go/manifest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// exampleIntegrationApp is the example integration's name in these tests.
// The name form oa-<agent>-integration registers only from a signed image or
// through application.manage, so the unsigned fixture image registers
// itself under this name with the same documents.
const exampleIntegrationApp = "example-integration"

// exampleMessageLifetime and exampleAnswerBy are the test messages' expiry
// and answer deadline: message data, well inside the send's seven-day bound.
const (
	exampleMessageLifetime = time.Hour
	exampleAnswerBy        = time.Hour
)

// exampleIntegrationDocuments are the example integration's two documents
// from the facade's oatest/agent/testdata/oa-example-integration, under the
// fixture's name.
func exampleIntegrationDocuments(t *testing.T) ([]byte, []byte) {
	t.Helper()
	return exampleIntegrationDocumentsNamed(t, exampleIntegrationApp)
}

// exampleIntegrationDocumentsNamed are the example integration's two
// documents under app.
func exampleIntegrationDocumentsNamed(t *testing.T, app string) ([]byte, []byte) {
	t.Helper()
	folder := privateInput(t, "..", "openabstractions-flat", "abstraction-facade", "go", "oatest", "agent", "testdata", "oa-example-integration")
	var documents [2][]byte
	for i, name := range []string{"application-manifest.json", "panel-manifest.json"} {
		raw, err := os.ReadFile(filepath.Join(folder, name))
		if err != nil {
			t.Fatal(err)
		}
		documents[i] = bytes.ReplaceAll(raw, []byte(`"oa-example-integration"`), []byte(`"`+app+`"`))
	}
	return documents[0], documents[1]
}

// exampleIntegrationHelper stands in for the integration's runtime-owned
// helper instance: it reads each wake as a WakeRequest, applies the
// declared tested range to a version it holds as the plug does, records the
// call and answers as the plug answers.
type exampleIntegrationHelper struct {
	mu      sync.Mutex
	version string
	// app is the integration's name; empty is exampleIntegrationApp.
	app string
	// answer is the refusal reason the helper answers, <outcome>:<reason>;
	// empty answers applied.
	answer string
	// sessionErr, when set, is why the helper could not be started or
	// reached; the wake answers as the gateway does.
	sessionErr error
	// late, when set, records the wake and answers as a wake call that
	// ended before the helper's answer arrived.
	late bool
	// hold, when set, keeps each wake unanswered until it closes or the
	// wake's caller leaves; held receives each held wake.
	hold  chan struct{}
	held  chan struct{}
	wakes []*msg.WakeRequest
}

func (e *exampleIntegrationHelper) wake(ctx context.Context, _, _, name string, payload []byte, authority func(context.Context) error) applicationMessageStartResult {
	app := e.app
	if app == "" {
		app = exampleIntegrationApp
	}
	if name != app || authority(ctx) != nil {
		return applicationMessageStartResult{State: "refused", Reason: "authority"}
	}
	e.mu.Lock()
	sessionErr := e.sessionErr
	e.mu.Unlock()
	if sessionErr != nil {
		return integrationSessionFailed(ctx, sessionErr)
	}
	call, err := msg.DecodeWakeRequest(payload)
	if err != nil {
		return applicationMessageStartResult{State: "unknown", Reason: "wake"}
	}
	e.mu.Lock()
	e.wakes = append(e.wakes, call)
	answer := e.answer
	if call.LimitHostTools && !manifest.InTested(&registrationwire.TestedVersions{Lowest: "1.0", Highest: "1.4"}, e.version) {
		answer = "unsupported:untested"
	}
	late := e.late
	hold, held := e.hold, e.held
	e.mu.Unlock()
	if hold != nil {
		held <- struct{}{}
		select {
		case <-hold:
		case <-ctx.Done():
			return applicationMessageStartResult{State: "unknown", Reason: "wake", Blocked: msg.WakeBlockedWakeFailed}
		}
	}
	if late {
		return applicationMessageStartResult{State: "unknown", Reason: "wake", Blocked: msg.WakeBlockedWakeFailed}
	}
	result := &applications.HostActivationResult{Outcome: applications.HostActivationOutcomeApplied}
	if answer != "" {
		result = &applications.HostActivationResult{Outcome: applications.HostActivationOutcomeRefused, Reason: answer}
		if strings.HasPrefix(answer, "unavailable") {
			result.Outcome = applications.HostActivationOutcomeUnavailable
		}
	}
	return integrationWakeResult(applications.EncodeHostActivationResult(result), "helper-instance")
}

func (e *exampleIntegrationHelper) calls() []*msg.WakeRequest {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]*msg.WakeRequest(nil), e.wakes...)
}

// TestExampleIntegrationThroughTheRegistry is P1's focused test: the
// example integration registers through the real applications@3 registry
// and schema after the person's Connect click, the person enrolls it, it
// receives a message in its closed chat, the runtime wakes that chat through
// the integration's wake verb with a WakeRequest carrying the message's
// pointer, an unsupported answer marks the chat wake_unsupported, and
// removal ends its wake. Its first case runs a plug built from package plug,
// whose chat opens a mailbox and receives a message.
func TestExampleIntegrationThroughTheRegistry(t *testing.T) {
	t.Run("plug_receives", examplePlugReceives)
	exampleIntegrationWakeFlow(t, "")
}

// TestIntegrationWakeChatGoneOnlyWhenRefused: an answer that carries
// not_found:chat under any outcome other than refused ends no chat.
func TestIntegrationWakeChatGoneOnlyWhenRefused(t *testing.T) {
	answer := func(outcome applications.HostActivationOutcome) applicationMessageStartResult {
		return integrationWakeResult(applications.EncodeHostActivationResult(&applications.HostActivationResult{Outcome: outcome, Reason: "not_found:chat"}), "helper-instance")
	}
	if got := answer(applications.HostActivationOutcomeUnavailable); got.ChatGone {
		t.Fatalf("an unavailable answer ended the chat: %+v", got)
	}
	if got := answer(applications.HostActivationOutcomeRefused); !got.ChatGone {
		t.Fatalf("a refused not_found:chat answer kept the chat: %+v", got)
	}
}

// TestIntegrationWakeSendsTheChatsRecheckedRecord: a chat bound with a
// launch is woken, and the integration receives chat with that launch. The
// chat's folder is then removed and created again under the same name; the
// next wake sends chat without launch.
func TestIntegrationWakeSendsTheChatsRecheckedRecord(t *testing.T) {
	exampleIntegrationWakeFlow(t, filepath.Join(t.TempDir(), "chat-folder"))
}

// wakeChatLaunch is the launch in a recorded wake call's chat, nil when the
// call carries none.
func wakeChatLaunch(t *testing.T, call *msg.WakeRequest) *msg.ChatLaunch {
	t.Helper()
	if call.Chat.ChatID != "chat-1" {
		t.Fatalf("wake chat %+v", call.Chat)
	}
	return call.Chat.Launch
}

// exampleWakeFlow is the example integration registered and enrolled, a
// sending agent, and a retained chat of the integration to send to.
type exampleWakeFlow struct {
	run     *selfRegisteredRun
	h       *applicationsHost
	store   *messageStore
	helper  *exampleIntegrationHelper
	policy  *runtimeRights
	actor   messageActor
	program string
	chat    string
	later   *atomic.Int64
	send    func(int) (string, *messageRecord, *msg.SendRequest)
	// sendIn sends message n to the chat context in.
	sendIn func(n int, in string) (string, *messageRecord, *msg.SendRequest)
	// newChat retains another chat of the integration and returns its
	// context.
	newChat func(id string) string
	// storeRoot is the message store's folder.
	storeRoot string
}

func newExampleWakeFlow(t *testing.T, folder string) *exampleWakeFlow {
	app, panel := exampleIntegrationDocuments(t)
	return newExampleWakeFlowOf(t, folder, app, panel)
}

// exampleHostUnlimitedDocuments are the example integration's documents
// with a wake whose turns cannot limit the host's tools.
func exampleHostUnlimitedDocuments(t *testing.T) ([]byte, []byte) {
	app, panel := exampleIntegrationDocuments(t)
	return app, bytes.ReplaceAll(panel, []byte(`"limits_host_tools": true`), []byte(`"limits_host_tools": false`))
}

func newExampleWakeFlowOf(t *testing.T, folder string, app, panel []byte) *exampleWakeFlow {
	return newExampleWakeFlowNamed(t, folder, exampleIntegrationApp, app, panel)
}

// newExampleWakeFlowNamed is newExampleWakeFlowOf for an integration
// registered under name with these documents.
func newExampleWakeFlowNamed(t *testing.T, folder, name string, app, panel []byte) *exampleWakeFlow {
	return newExampleWakeFlowImageNamed(t, folder, name, func(program string) {
		if err := os.WriteFile(program, namedResourcesPE(true, []string{oasetup.ApplicationManifestResourceName, oasetup.ApplicationPanelResourceName}, [][]byte{app, panel}), 0o600); err != nil {
			t.Fatal(err)
		}
	})
}

// newExampleWakeFlowImage is the example wake flow whose integration image
// write places at the program path.
func newExampleWakeFlowImage(t *testing.T, folder string, write func(program string)) *exampleWakeFlow {
	return newExampleWakeFlowImageNamed(t, folder, exampleIntegrationApp, write)
}

// newExampleWakeFlowImageNamed is newExampleWakeFlowImage for an integration
// registered under name.
func newExampleWakeFlowImageNamed(t *testing.T, folder, name string, write func(program string)) *exampleWakeFlow {
	run, subject, program := newPanelRun(t)
	// later moves the directory's clock on, so a later wake falls outside the
	// hourly start budget of the earlier ones.
	later := new(atomic.Int64)
	clock := run.d.now
	run.d.now = func() time.Time { return clock().Add(time.Duration(later.Load())) }
	agent1478Attach(t, run)
	panelProgram := run.f.panel.Program
	run.d.connectPanel = func(program string) bool { return identity.SameSubjectProgram(program, panelProgram) }
	write(program)
	// The person's Connect click names the image; the integration's own
	// registration of exactly that image is registered and nobody is asked.
	pin, _ := imagePin(t, program)
	if out := run.d.expectConnect(run.ctx, run.f.panel, applications.ConnectExpectation{Application: name, Program: program, SHA256: pin}); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("Connect: %+v", out)
	}
	if out := run.d.registerApplicationV3(run.ctx, subject, fileid.Self, program, ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("registration: %+v", out)
	}
	run.d.mu.RLock()
	state := run.d.v3.entries[name].State
	run.d.mu.RUnlock()
	if state != "enabled" {
		t.Fatalf("the connected registration is %q", state)
	}
	declared, ok := run.d.keptIntegrationWake(run.ctx, name)
	if !ok || declared.proven || declared.manifest == nil {
		t.Fatalf("the wake declaration: %+v %v", declared, ok)
	}
	// The person enrolls the integration and a sending agent.
	sender := testProgram(t)
	agent1478Register(t, run, "sender", sender)
	for _, enrolled := range []string{"sender", name} {
		exampleIntegrationEnroll(t, run, enrolled)
	}
	run.d.messageStartSession = func() (string, error) { return "windows:1", nil }

	policy := run.f.a.rights
	for _, action := range []string{ActionApplicationMessage, grants.ApplicationMessageStartAction, grants.ApplicationMessageFullToolsAction} {
		if err := policy.policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	// The runtime orders its rules' commits, as composeRights does.
	if err := policy.policy.EnableRevisionDecisions(rightsRevisionLabel(nil)); err != nil {
		t.Fatal(err)
	}
	actor := messageActor{Account: policy.owner, Program: sender, Application: "sender", Context: "source"}
	if err := policy.policy.Set(rights.Subject{Account: actor.Account, Program: actor.Program}, ActionApplicationMessage, "app:"+name, true); err != nil {
		t.Fatal(err)
	}
	storeRoot := t.TempDir()
	store, err := openMessageStore(storeRoot, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	helper := &exampleIntegrationHelper{version: "1.5", app: name}
	ctx, cancel := context.WithCancel(run.ctx)
	h := &applicationsHost{directory: run.d, messages: store, messageRights: policy, ctx: ctx, cancel: cancel, integrations: helper, report: func(err error) { t.Log(err) }}
	t.Cleanup(func() {
		cancel()
		h.personStops.Wait()
	})
	// Up to four wakes of the chat within the hour.
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		value := defaultMessageStartSettings()
		value.PerHour = 4
		return value, nil
	}
	claim := &msg.ChatBinding{ChatID: "chat-1", ChatTitle: "Plan"}
	if folder != "" {
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		claim.Launch = &msg.ChatLaunch{Session: "chat-1", Cwd: folder, Origin: msg.ChatOriginCli, Mode: msg.ChatModeDefault}
	}
	chat, err := store.contextForChat(run.ctx, run.d.owner, subject.Program, "chat-1", claim)
	if err != nil {
		t.Fatal(err)
	}
	sendIn := func(n int, in string) (string, *messageRecord, *msg.SendRequest) {
		t.Helper()
		request := msg.SendRequest{To: "app:" + name, Context: in, Kind: msg.KindQuestion, Subject: "question", Body: "private body",
			IdempotencyKey: "question-" + string(rune('a'+n)), ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(), AnswerByUnixMs: time.Now().Add(exampleAnswerBy).UnixMilli()}
		if got := store.accept(run.ctx, actor, subject.Program, request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(got)
		}
		key := store.key(actor, request.IdempotencyKey)
		r, err := store.readRecord(run.ctx, key)
		if err != nil || r == nil {
			t.Fatal(err)
		}
		return key, r, &request
	}
	send := func(n int) (string, *messageRecord, *msg.SendRequest) {
		t.Helper()
		return sendIn(n, chat)
	}
	newChat := func(id string) string {
		t.Helper()
		other, err := store.contextForChat(run.ctx, run.d.owner, subject.Program, id, &msg.ChatBinding{ChatID: id, ChatTitle: id})
		if err != nil {
			t.Fatal(err)
		}
		return other
	}
	return &exampleWakeFlow{run: run, h: h, store: store, helper: helper, policy: policy, actor: actor, program: program, chat: chat, later: later, send: send, sendIn: sendIn, newChat: newChat, storeRoot: storeRoot}
}

// exampleIntegrationWakeFlow registers, enrolls and wakes the example
// integration. With folder set, the chat is bound with a launch in folder,
// and the flow checks the launch the wake carries before and after the
// folder is replaced.
func exampleIntegrationWakeFlow(t *testing.T, folder string) {
	f := newExampleWakeFlow(t, folder)
	run, h, store, helper, policy, actor, program, chat, later, send := f.run, f.h, f.store, f.helper, f.policy, f.actor, f.program, f.chat, f.later, f.send

	// Receive. The image carries no OA release proof, so wake starts off:
	// nobody is asked, nothing is woken, and the send says receiver_closed.
	key, r, _ := send(0)
	asked := 0
	h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, action, resource string) string {
		asked++
		return "pending"
	}
	if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if asked != 0 || len(helper.calls()) != 0 {
		t.Fatalf("wake off asked %d and woke %v", asked, helper.calls())
	}

	// The person allows all of the integration's tools for turns this sender
	// starts, on the Permissions page: wake is on for this sender, with the
	// host's tools unlimited, so a host version outside tested is woken.
	if err := policy.policy.Set(rights.Subject{Account: run.d.owner, Program: identity.NormalizeSubjectProgram(program)}, grants.ApplicationMessageFullToolsAction, "app:"+actor.Application, true); err != nil {
		t.Fatal(err)
	}
	// The sender's start permit toward the integration is asked once, as for
	// every start, and allowed.
	resource := ""
	h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, action, target string) string {
		resource = target
		return "pending"
	}
	if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if resource == "" || len(helper.calls()) != 0 {
		t.Fatalf("no start permit asked (%q) or a wake before it %v", resource, helper.calls())
	}
	if err := policy.policy.Set(rights.Subject{Account: actor.Account, Program: actor.Program}, grants.ApplicationMessageStartAction, resource, true); err != nil {
		t.Fatal(err)
	}
	if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	// A woken turn: the wake verb got the chat's context and the message's
	// pointer, the wake key the chat's headers project. The chat's helper
	// passes it to Wait as its wake ticket, which makes the turn reply-only.
	calls := helper.calls()
	pointer, err := store.wakeForRecord(run.ctx, messageActor{Account: r.Actor.Account, Program: r.Receiver, Context: chat}, key, r)
	if err != nil || len(calls) != 1 || calls[0].Context != chat || calls[0].Pointer != pointer || pointer == "" || calls[0].LimitHostTools {
		current, _ := store.readRecord(run.ctx, key)
		var start *messageStartAttempt
		if current != nil {
			start = current.Start
		}
		t.Fatalf("wake calls %v, pointer %q %v; the start's record %+v", calls, pointer, err, start)
	}
	if current, err := store.readRecord(run.ctx, key); err != nil || current.Start == nil || current.Start.State != "ready" {
		t.Fatalf("the woken start's record: %+v %v", current, err)
	}
	if launch := wakeChatLaunch(t, calls[0]); folder == "" && launch != nil || folder != "" && (launch == nil || launch.Cwd != folder) {
		t.Fatalf("the wake's chat launch %+v; want the chat's recorded launch", launch)
	}
	if folder != "" {
		// The folder is replaced under the same name: its file identity
		// changed, and the next wake carries the chat without its launch.
		if err := os.Remove(folder); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		key, r, _ = send(1)
		if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
			t.Fatal(err)
		}
		calls = helper.calls()
		if len(calls) != 2 {
			t.Fatalf("the second wake: %v", calls)
		}
		if launch := wakeChatLaunch(t, calls[1]); launch != nil {
			t.Fatalf("a replaced folder reached the wake: %+v", launch)
		}
		return
	}

	// The agent program can no longer start a turn: the integration answers
	// unsupported, the start is refused, and the chat is marked
	// wake_unsupported, so senders see receiver_closed and the message waits.
	helper.mu.Lock()
	helper.answer = "unsupported:no_turn"
	helper.mu.Unlock()
	key, r, _ = send(1)
	if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if got := helper.calls(); len(got) != 2 {
		t.Fatalf("the second wake: %v", got)
	}
	if current, err := store.readRecord(run.ctx, key); err != nil || current.Start == nil || current.Start.State != "refused" {
		t.Fatalf("the unsupported start's record: %+v %v", current, err)
	}
	if blocked := store.chatWakeBlocked(run.ctx, r.Actor.Account, r.Receiver, chat); blocked == nil || *blocked != msg.WakeBlockedWakeUnsupported {
		t.Fatalf("the chat after an unsupported wake: %v", blocked)
	}
	if last, _ := run.d.integrationWakes.last(exampleIntegrationApp, actor.Application); !last.on || last.limitHostTools {
		t.Fatalf("the decision under the person's rule: %+v", last)
	}

	// OA cannot start or reach the chat's helper: each cause marks the
	// chat with its reason, a sender reads receiver_watching false with it,
	// and the message waits. A helper that wakes the chat again clears it.
	for i, c := range []struct {
		err  error
		want msg.WakeBlocked
	}{
		{helperBlocked(msg.WakeBlockedHelperUnsigned, errors.New("applications@3: signed source changed")), msg.WakeBlockedHelperUnsigned},
		{helperBlocked(msg.WakeBlockedHelperOtherPublisher, errors.New("applications@3: signed source changed")), msg.WakeBlockedHelperOtherPublisher},
		{helperBlocked(msg.WakeBlockedHelperMissing, fs.ErrNotExist), msg.WakeBlockedHelperMissing},
		{errors.New("integration: instance ended"), msg.WakeBlockedWakeFailed},
	} {
		later.Add(int64(time.Hour))
		helper.mu.Lock()
		helper.sessionErr, helper.answer = c.err, ""
		helper.mu.Unlock()
		key, r, _ := send(10 + i)
		if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
			t.Fatal(err)
		}
		if blocked := store.chatWakeBlocked(run.ctx, r.Actor.Account, r.Receiver, chat); blocked == nil || *blocked != c.want {
			t.Fatalf("the chat after %v: %v, want %s", c.err, blocked, c.want)
		}
	}
	later.Add(int64(time.Hour))
	helper.mu.Lock()
	helper.sessionErr = nil
	helper.mu.Unlock()
	key, r, _ = send(20)
	if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if blocked := store.chatWakeBlocked(run.ctx, r.Actor.Account, r.Receiver, chat); blocked != nil {
		t.Fatalf("a chat its helper woke again stays blocked: %v", *blocked)
	}

	// The program is open or runs a turn, or could not prepare the turn:
	// no turn began, so the start counts no try and holds no hourly start.
	for i, answer := range []string{"unavailable:busy", "unavailable:not_started"} {
		later.Add(int64(time.Hour))
		helper.mu.Lock()
		helper.answer = answer
		helper.mu.Unlock()
		key, r, _ := send(30 + i)
		if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
			t.Fatal(err)
		}
		current, err := store.readRecord(run.ctx, key)
		if err != nil || current.Start == nil || current.Start.State != "unknown" || current.Start.Tries != 0 {
			t.Fatalf("the start after %s: %+v %v", answer, current.Start, err)
		}
		raw, _ := os.ReadFile(filepath.Join(run.d.dir, applicationMessageStartsFile))
		if starts, err := decodeApplicationMessageStarts(raw); err == nil {
			for _, held := range starts.Reservations {
				if held.Attempt == current.Start.Attempt || strings.HasPrefix(held.Message, key) {
					t.Fatalf("%s left an hourly start: %+v", answer, held)
				}
			}
		}
		if blocked := store.chatWakeBlocked(run.ctx, r.Actor.Account, r.Receiver, chat); blocked != nil && *blocked == msg.WakeBlockedWakeUnsupported {
			t.Fatalf("%s marked the chat wake_unsupported", answer)
		}
	}

	// An answer about another chat at the same address leaves this chat's
	// retained record in place.
	if err := store.endRetainedChat(run.ctx, r.Actor.Account, r.Receiver, chat, "chat-2"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.wakeChat(run.ctx, r.Actor.Account, r.Receiver, chat); err != nil {
		t.Fatalf("an answer about another chat ended this chat's record: %v", err)
	}

	// The agent program no longer has the chat: the integration answers
	// not_found:chat and the chat's retained record ends.
	helper.mu.Lock()
	helper.answer = "not_found:chat"
	helper.mu.Unlock()
	key, r, _ = send(2)
	if err := h.progressMessageStartSettled(run.ctx, key, r); err != nil {
		t.Fatal(err)
	}
	if got := helper.calls(); len(got) != 6 {
		t.Fatalf("the sixth wake: %v", got)
	}
	if _, err := store.wakeChat(run.ctx, r.Actor.Account, r.Receiver, chat); err == nil {
		t.Fatal("a chat its program no longer has keeps its retained record")
	}

	// Remove: the registration goes and so does its wake.
	run.d.mu.RLock()
	revision := run.d.v3.entries[exampleIntegrationApp].Revision
	run.d.mu.RUnlock()
	if out := run.d.changeApplicationV3(run.ctx, run.f.panel, exampleIntegrationApp, revision, "remove"); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("remove: %+v", out)
	}
	waitDirectory(t, run.d, func() bool {
		run.d.mu.RLock()
		defer run.d.mu.RUnlock()
		_, kept := run.d.v3.entries[exampleIntegrationApp]
		return !kept
	})
	if _, ok := run.d.keptIntegrationWake(run.ctx, exampleIntegrationApp); ok {
		t.Fatal("a removed integration keeps its wake")
	}
}

// exampleIntegrationEnroll is the person's Connect enrolling name's agent
// connection through SetAgentEnrollment. The enrollment question it still
// raises on this tree is the person's answer, until the Connect enrolls
// without one.
func exampleIntegrationEnroll(t *testing.T, run *selfRegisteredRun, name string) {
	t.Helper()
	agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")
}
