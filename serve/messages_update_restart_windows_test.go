//go:build oa_identitytest && windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestMessagesForeignReplacementAtSamePathDoesNotReadWaitingMail(t *testing.T) {
	identity.IdentityTestTrust(t, map[string]identity.Code{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	f := messagesObserveFixture(t)
	run := f.run
	const application = "other-agent"
	_, chatContext := messagesTypedChatAt(t, f, f.other, application, "foreign-chat", "Foreign", "source-foreign-before")
	sender := messageActor{Account: f.self.Account, Program: f.selfProgram, ObservedProgram: f.self.Program, Application: "native-agent", Context: "source"}
	waiting := f.store.accept(run.ctx, sender, f.otherProgram, msg.SendRequest{To: "app:" + application, Context: chatContext,
		Kind: msg.KindNote, Body: "waiting before foreign program", IdempotencyKey: "foreign-waiting", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}, false, "")
	if waiting.Outcome != msg.OutcomeSent {
		t.Fatal(waiting)
	}
	// Release the test process and its retained identity before replacing the
	// executable. Use the same bounded Windows sharing retry as the pin tests.
	f.other.call.Close()
	f.stopOther()
	installPublisherApp(t, f.otherProgram, publisherAppBuild(t, raw, "foreign-replacement"))
	run.restart(t)
	run.d.connectRules = run.f.a.rights
	run.f.a.rights.applications = run.d
	run.d.decide = func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationAnnounce {
			return true, nil
		}
		return run.f.a.rights.decide(ctx, subject, action, resource).Outcome == rwire.DecisionOutcomePermitted, nil
	}
	run.d.operator = run.f.a.rights.isOperator
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	store, err := openMessageStore(run.state, func() time.Time { return *f.now })
	if err != nil {
		t.Fatal(err)
	}
	host := &applicationsHost{directory: run.d, messages: store, messageRights: run.f.a.rights}
	call, _ := messages1608CallImage(t, f.otherProgram)
	receiver := &messagesReceiver{host: host, call: call, ctx: run.ctx}
	pin, err := call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	presence := run.d.announceInSession(run.ctx, subject, session, wire.ApplicationPresence{Application: application, LeaseMs: 60000,
		Contexts: []wire.ApplicationContext{{Name: "source-foreign-after"}, {Name: chatContext}}})
	if presence.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(presence)
	}
	if opened, err := receiver.InboxOpenChat(presence.Instance, "source-foreign-after", "", msg.ChatBinding{}); err != nil || opened.Outcome == msg.OutcomeOpened {
		t.Fatal("foreign program opened its source", opened, err)
	}
	if reopened, err := receiver.InboxOpenChat(presence.Instance, "source-foreign-after", "", msg.ChatBinding{ChatID: "foreign-chat", SourceInstance: presence.Instance}); err != nil || reopened.Outcome == msg.OutcomeOpened || reopened.Outcome == msg.OutcomePage {
		t.Fatal("foreign program reopened the chat", reopened, err)
	}
	if page, err := receiver.Wait(presence.Instance, chatContext, msg.ViewBody, "", "", 0); err != nil || len(page.Messages) != 0 {
		t.Fatal("foreign program read waiting mail", page, err)
	}
	if read := run.d.readAgentEnrollment(run.ctx, run.f.panel, application); read.Enrollment == nil || read.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatal("foreign program kept the enrollment", read)
	}
}

func TestMessagesChatsSurviveIntegrationUpdateAndRuntimeRestart(t *testing.T) {
	for _, signed := range []bool{false, true} {
		name := "unsigned"
		if signed {
			name = "unsigned to signed"
		}
		t.Run(name, func(t *testing.T) { testMessagesChatsSurviveUpdate(t, signed) })
	}
}

func testMessagesChatsSurviveUpdate(t *testing.T, signed bool) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	updateData := raw
	trust := map[string]identity.Code{}
	if signed {
		updateData = publisherAppBuild(t, raw, "signed-update")
		sum := sha256.Sum256(updateData)
		trust[hex.EncodeToString(sum[:])] = identity.Code{Organization: "Example Software Ltd", CommonName: "Example Software Ltd",
			Product: "Example Agent", OriginalName: "other-agent.exe", Subject: "Example Software Ltd"}
	}
	identity.IdentityTestTrust(t, trust)

	f := messagesObserveFixture(t)
	run := f.run
	const application = "other-agent"
	_, first := messagesTypedChatAt(t, f, f.other, application, "updated-chat-one", "One", "source-updated-one")
	_, second := messagesTypedChatAt(t, f, f.other, application, "updated-chat-two", "Two", "source-updated-two")
	sender := messageActor{Account: f.self.Account, Program: f.selfProgram, ObservedProgram: f.self.Program, Application: "native-agent", Context: "source"}
	firstSent := f.store.accept(run.ctx, sender, f.otherProgram, msg.SendRequest{To: "app:" + application, Context: first,
		Kind: msg.KindNote, Body: "waiting one", IdempotencyKey: "waiting-one", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}, false, "")
	secondSent := f.store.accept(run.ctx, sender, f.otherProgram, msg.SendRequest{To: "app:" + application, Context: second,
		Kind: msg.KindNote, Body: "waiting two", IdempotencyKey: "waiting-two", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}, false, "")
	if firstSent.Outcome != msg.OutcomeSent || secondSent.Outcome != msg.OutcomeSent {
		t.Fatal("waiting mail", firstSent, secondSent)
	}
	before := run.d.readAgentEnrollment(run.ctx, run.f.panel, application)
	if before.Enrollment == nil || before.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatal(before)
	}
	root := t.TempDir()
	source := filepath.Join(root, "installed.exe")
	if err := os.WriteFile(source, updateData, 0o600); err != nil {
		t.Fatal(err)
	}
	staged := f.otherProgram + ".staged"
	if err := os.WriteFile(staged, updateData, 0o600); err != nil {
		t.Fatal(err)
	}
	run.d.agentCompanionProducer = &agentCompanionFixture{}
	run.d.agentExcluded = func(_ context.Context, program, key string) (bool, error) {
		return identity.SameFile(program, source)
	}
	request := applications.AgentUpdateRequest{SourceProgram: source,
		Members: []applications.AgentUpdateMember{{Application: application, ExpectedRevision: before.Enrollment.Revision, StagedProgram: staged}}}
	prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if prepared.Outcome != applications.OutcomeApplied || prepared.Reason != "permission_pending" || prepared.Question == "" {
		t.Fatalf("prepare update: %+v", prepared)
	}
	answer(t, run.f, prepared.Question, "update")
	publishAgentUpdateFixture(t, request)
	committed := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent)
	if committed.Outcome != applications.OutcomeApplied || committed.Reason != "updated" {
		t.Fatalf("commit update: %+v", committed)
	}

	run.restart(t)
	run.d.decide = func(ctx context.Context, subject rwire.Subject, action, resource string) (bool, error) {
		if action == ActionApplicationAnnounce {
			return true, nil
		}
		return run.f.a.rights.decide(ctx, subject, action, resource).Outcome == rwire.DecisionOutcomePermitted, nil
	}
	run.d.operator = run.f.a.rights.isOperator
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	store, err := openMessageStore(run.state, func() time.Time { return *f.now })
	if err != nil {
		t.Fatal(err)
	}
	host := &applicationsHost{directory: run.d, messages: store, messageRights: run.f.a.rights}
	run.f.a.rights.applications = run.d

	for _, chat := range []struct {
		id, source, context, body, messageID string
	}{{"updated-chat-one", "source-after-one", first, "waiting one", firstSent.MessageID},
		{"updated-chat-two", "source-after-two", second, "waiting two", secondSent.MessageID}} {
		call, _ := messages1608CallImage(t, f.otherProgram)
		receiver := &messagesReceiver{host: host, call: call, ctx: run.ctx}
		pin, err := call.RetainProcess()
		if err != nil {
			t.Fatal(err)
		}
		_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
		pin.Close()
		if err != nil {
			t.Fatal(err)
		}
		presence := run.d.announceInSession(run.ctx, subject, session, wire.ApplicationPresence{Application: application, LeaseMs: 60000,
			Contexts: []wire.ApplicationContext{{Name: chat.source}, {Name: chat.context}}})
		if presence.Outcome != wire.ApplicationOutcomeApplied {
			t.Fatal(presence)
		}
		if opened, err := receiver.InboxOpenChat(presence.Instance, chat.source, "", msg.ChatBinding{}); err != nil || opened.Outcome != msg.OutcomeOpened {
			t.Fatal("source after update", opened, err)
		}
		if reopened, err := receiver.InboxOpenChat(presence.Instance, chat.source, "", msg.ChatBinding{ChatID: chat.id, SourceInstance: presence.Instance}); err != nil || reopened.Outcome != msg.OutcomeOpened || reopened.Context != chat.context {
			t.Fatal("chat after update", reopened, err)
		}
		page, err := receiver.Wait(presence.Instance, chat.context, msg.ViewBody, "", "", 0)
		found := false
		for _, message := range page.Messages {
			found = found || message.Body == chat.body
		}
		if err != nil || !found {
			t.Fatal("waiting mail after update", page, err)
		}
		if reply, err := receiver.Reply(presence.Instance, chat.context, chat.messageID, "reply to "+chat.body); err != nil || reply.Outcome != msg.OutcomeSent {
			t.Fatal("reply after update", reply, err)
		}
		if chat.id == "updated-chat-one" {
			out, err := receiver.Send(presence.Instance, chat.source, msg.SendRequest{To: "app:native-agent", Context: "source",
				Kind: msg.KindNote, Body: "after update to native", IdempotencyKey: "after-update-to-native",
				ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()})
			if err != nil || out.Outcome != msg.OutcomeSent {
				t.Fatal("messaging another app after update", out, err)
			}
		}
	}
	history, _, err := run.f.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range history {
		if record.Pending() {
			t.Fatal("an update restart asked a question", record)
		}
	}
}

func TestChangedAllowResumesEnrollmentAfterPinRestart(t *testing.T) {
	identity.IdentityTestTrust(t, map[string]identity.Code{})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	app := filepath.Join(t.TempDir(), "Chat.exe")
	first, second := publisherAppBuild(t, raw, "keep-before"), publisherAppBuild(t, raw, "keep-after")
	installPublisherApp(t, app, first)
	run := agent1478Fixture(t)
	const name = "native-agent"
	program := identity.NormalizeSubjectProgram(app)
	agent1478Register(t, run, name, program)
	kept := agent1478Set(t, run, name, "", true)
	answer(t, run.f, agent1478Question(t, run, name).ID, "keep")
	agent1478Wait(t, run, name, "enrolled")
	state := t.TempDir()
	r := testRights(t, state)
	subject := rwire.Subject{Account: r.owner, Program: program}
	const action, resource = "abstraction.router/route", "keep-restart"
	if err := r.policy.Set(subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	peer, stop := connectPublisherApp(t, app)
	err = r.Require(run.ctx, peer, action, resource)
	stop()
	if err != nil {
		t.Fatal(err)
	}
	installPublisherApp(t, app, second)
	run.d.connectRules = r
	if got := run.d.currentAgentEnrollment(run.ctx, name); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatal("before Allow", got)
	}
	if ok, err := r.policy.ResolveChangedProgram(run.ctx, subject, buildSHA(first), buildSHA(second), true); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// Stop before any enrollment read or write, then reopen both owners.
	r.close()
	run.restart(t)
	r = testRights(t, state)
	defer r.close()
	run.d.connectRules = r
	run.d.operator = run.f.a.rights.isOperator
	run.d.agentExcluded = func(context.Context, string, string) (bool, error) { return false, nil }
	got := run.d.currentAgentEnrollment(run.ctx, name)
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("after restart: %+v %+v", got, got.Enrollment)
	}
	peer, stop = connectPublisherApp(t, app)
	defer stop()
	if err := r.Require(run.ctx, peer, action, resource); err != nil {
		t.Fatal(err)
	}
	var capture applicationAgentAdmission
	ok, err := run.d.withApplicationAgentCapture(run.ctx, peer, name, nil, &capture, nil)
	if err != nil || !ok || capture.enrollmentIdentity != kept.Revision || capture.Image.Hash != buildSHA(second) {
		t.Fatalf("admission %v %v identity %q want %q digest %q", ok, err, capture.enrollmentIdentity, kept.Revision, capture.Image.Hash)
	}
}
