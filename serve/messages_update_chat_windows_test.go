//go:build windows

package main

import (
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A chat bound under an earlier approval of an integration keeps its mailbox
// when the same app, program path and account is approved again with a new
// enrollment identity.
func TestMessagesNativeChatReopensAfterIntegrationUpdateReapproval(t *testing.T) {
	f := messagesObserveFixture(t)
	const application = "native-agent"
	_, canonical := messagesTypedChatAt(t, f, f.reader, application, "prior-chat", "Previous", "source-old")
	run := f.run
	before := run.d.readAgentEnrollment(run.ctx, run.f.panel, application)
	if before.Enrollment == nil {
		t.Fatal(before)
	}
	disabled := agent1478Set(t, run, application, before.Enrollment.Revision, false)
	agent1478Set(t, run, application, disabled.Revision, true)
	question := agent1478Question(t, run, application)
	answer(t, run.f, question.ID, "keep")
	agent1478Wait(t, run, application, "enrolled")

	call, _ := messages1608Call(t)
	receiver := &messagesReceiver{host: f.reader.host, call: call, ctx: f.reader.ctx}
	const source = "source-under-new-keep"
	instance := messages1608Presence(t, run, call, "", source)
	if opened, err := receiver.InboxOpenChat(instance, source, "", msg.ChatBinding{}); err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatal("new approval did not admit its source", opened, err)
	}
	claim := msg.ChatBinding{ChatID: "prior-chat", SourceInstance: instance}
	reopened, err := receiver.InboxOpenChat(instance, source, "", claim)
	if err != nil || (reopened.Outcome != msg.OutcomeOpened && reopened.Outcome != msg.OutcomePage) || reopened.Context != canonical {
		t.Fatal("approving the same app again did not reopen its earlier chat", reopened, err)
	}
	pin, err := call.RetainProcess()
	if err != nil {
		t.Fatal(err)
	}
	_, subject, session, _, err := nativeInboxPeer(pin, time.Now())
	pin.Close()
	if err != nil {
		t.Fatal(err)
	}
	declared := run.d.announceInSession(run.ctx, subject, session, wire.ApplicationPresence{Application: application, Instance: instance, LeaseMs: 60000,
		Contexts: []wire.ApplicationContext{{Name: source}, {Name: canonical}}})
	if declared.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(declared)
	}
	if reopened, err = receiver.InboxOpenChat(instance, source, "", claim); err != nil || reopened.Outcome != msg.OutcomeOpened || reopened.Context != canonical {
		t.Fatal("reopened chat did not open its inbox after declaration", reopened, err)
	}
	actor := messageActor{Account: f.otherSubject.Account, Program: f.otherProgram, ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "source"}
	sent := f.store.accept(f.run.ctx, actor, f.selfProgram, msg.SendRequest{To: "app:" + application, Context: canonical, Kind: msg.KindNote, Body: "after update", IdempotencyKey: "after-update", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	body, err := receiver.Wait(instance, canonical, msg.ViewBody, "", "", 0)
	gotMail := false
	for _, message := range body.Messages {
		gotMail = gotMail || message.Body == "after update"
	}
	if err != nil || !gotMail {
		t.Fatal("reopened chat did not receive new mail", body, err)
	}
	if reply, err := receiver.Reply(instance, canonical, sent.MessageID, "after update reply"); err != nil || reply.Outcome != msg.OutcomeSent {
		t.Fatal("reopened chat did not reply", reply, err)
	}
}

// Removing an application still ends its chats: re-enrolling the same app and
// program path does not reopen a chat bound before removal.
func TestMessagesNativeChatEndsAfterApplicationRemoval(t *testing.T) {
	f := messagesObserveFixture(t)
	run := f.run
	const application = "native-agent"
	_, chat := messagesTypedChatAt(t, f, f.reader, application, "removed-chat", "Removed chat", "source-removed")
	if chat == "" {
		t.Fatal("chat bound")
	}
	if got := run.d.remove(run.ctx, run.f.panel, application); got.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal("remove", got)
	}
	agent1478Register(t, run, application, f.selfProgram)
	pending := agent1478Set(t, run, application, "", true)
	if pending.State != applications.AgentEnrollmentStatePending {
		t.Fatal(pending)
	}
	question := agent1478Question(t, run, application)
	answer(t, run.f, question.ID, "keep")
	agent1478Wait(t, run, application, "enrolled")
	call, _ := messages1608Call(t)
	receiver := &messagesReceiver{host: f.reader.host, call: call, ctx: f.reader.ctx}
	const source = "source-removed-new"
	instance := messages1608Presence(t, run, call, "", source)
	if opened, err := receiver.InboxOpenChat(instance, source, "", msg.ChatBinding{}); err != nil || opened.Outcome != msg.OutcomeOpened {
		t.Fatal("re-enrolled app did not admit its source", opened, err)
	}
	out, err := receiver.InboxOpenChat(instance, source, "", msg.ChatBinding{ChatID: "removed-chat", SourceInstance: instance})
	if err != nil || out.Outcome != msg.OutcomeEnded {
		t.Fatal("removed app's chat reopened", out, err)
	}
}

// A fresh approval of an app reaches only the chats bound under that app's
// program path and account; another program path or account gets nothing.
func TestMessagesChatReapprovalDoesNotCrossProgramOrAccount(t *testing.T) {
	f := messagesObserveFixture(t)
	_, old := messagesTypedChatAt(t, f, f.reader, "native-agent", "bound-chat", "Bound chat", "source-bound")
	actor := messageActor{Account: f.otherSubject.Account, Program: f.otherProgram, ObservedProgram: f.otherSubject.Program, Application: "other-agent", Context: "source"}
	sent := f.store.accept(f.run.ctx, actor, f.selfProgram, msg.SendRequest{To: "app:native-agent", Context: old, Kind: msg.KindNote, Body: "private", IdempotencyKey: "private", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	_, otherProgram := messagesTypedChatAt(t, f, f.other, "other-agent", "bound-chat", "Other program", "source-other")
	if otherProgram == old {
		t.Fatal("another program path reused the bound chat")
	}
	if page := f.other.headersWait(otherProgram, "", 0); page.Outcome != msg.OutcomePage || len(page.Headers) != 0 {
		t.Fatal("another program path read the bound chat", page)
	}
	freshIdentity := strings.Repeat("ab", 24)
	otherAccount := f.self.Account + "-elsewhere"
	got, err := f.store.contextForAdmittedChat(f.run.ctx, otherAccount, f.selfProgram, "bound-chat", messageChatAdmission{Identity: freshIdentity}, &msg.ChatBinding{ChatID: "bound-chat"})
	if err != nil || got == "" || got == old {
		t.Fatal("another account acquired the bound chat", got, err)
	}
	if refs, err := f.store.queueCandidates(f.run.ctx, otherAccount, f.selfProgram, got); err != nil || len(refs) != 0 {
		t.Fatal("another account saw the bound inbox", refs, err)
	}
	otherProgramPath := f.selfProgram + "-elsewhere"
	got, err = f.store.contextForAdmittedChat(f.run.ctx, f.self.Account, otherProgramPath, "bound-chat", messageChatAdmission{Identity: freshIdentity}, &msg.ChatBinding{ChatID: "bound-chat"})
	if err != nil || got == "" || got == old {
		t.Fatal("another program path acquired the bound chat", got, err)
	}
	if refs, err := f.store.queueCandidates(f.run.ctx, f.self.Account, otherProgramPath, got); err != nil || len(refs) != 0 {
		t.Fatal("another program path saw the bound inbox", refs, err)
	}
}
