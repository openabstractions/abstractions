//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// fullToolsChat is a chat of native-agent that a helper process holds and
// sends from, as Claude's and Codex's helpers do.
type fullToolsChat struct {
	receiver *messagesReceiver
	instance string
	source   string
	context  string
}

// fullToolsChatAt opens chat for a new helper process with its own
// connection context source. The same chat opened again is its move.
func fullToolsChatAt(t *testing.T, r *fullToolsRun, chat, source string) fullToolsChat {
	t.Helper()
	call, _ := messages1608Call(t)
	helper := &messagesReceiver{host: r.f.reader.host, call: call, ctx: r.f.run.ctx}
	instance, canonical := messagesTypedChatAt(t, r.f, helper, "native-agent", chat, "", source)
	return fullToolsChat{receiver: helper, instance: instance, source: source, context: canonical}
}

// send sends the receiving chat a note from c, stating returnContext as the
// chat to answer.
func (c fullToolsChat) send(t *testing.T, r *fullToolsRun, key, returnContext string) msg.SendResult {
	t.Helper()
	out, err := c.receiver.SendChat(c.instance, c.source, msg.ChatSendRequest{Request: messagesStateRequest(r.f, key, msg.KindNote), ReturnContext: returnContext})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *fullToolsRun) record(t *testing.T, sent msg.SendResult) *messageRecord {
	t.Helper()
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal("the note was not sent", sent)
	}
	record, _, err := r.f.other.host.messages.readByID(t.Context(), sent.MessageID)
	if err != nil || record == nil {
		t.Fatal("the sent note", record, err)
	}
	return record
}

func (r *fullToolsRun) receiving() messageActor {
	return messageActor{Account: r.f.otherSubject.Account, Program: r.f.otherProgram, Application: "other-agent", Context: "target"}
}

func (r *fullToolsRun) level(t *testing.T, record *messageRecord) bool {
	t.Helper()
	return r.f.other.host.messageToolLevel(t.Context(), record, r.f.otherSubject.Account, "other-agent", r.f.otherProgram, r.f.other.host.directory.readReceiverWake(t.Context(), "other-agent"))
}

// pending counts the open full-tools questions on resource.
func (r *fullToolsRun) pending(t *testing.T, resource string) int {
	t.Helper()
	records, _, err := r.f.run.f.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, record := range records {
		if record.Pending() && record.Permission != nil && len(record.Permission.Targets) == 1 && record.Permission.Targets[0].Resource == resource {
			n++
		}
	}
	return n
}

func (r *fullToolsRun) allow(t *testing.T, question string) {
	t.Helper()
	answer(t, r.f.run.f, question, "allow")
	snapshot, err := r.f.run.f.a.rights.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	if edit, err := r.f.run.f.a.applyOperatorAllow(r.f.run.ctx, r.f.run.f.panel, snapshot.Revision, question, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatal("the person's Allow", edit, err)
	}
}

// The person's full-tools Allow names the sender's chat the runtime proved
// the sender's live connection holds. When the sender's helper starts again
// with a new connection context, the same chat keeps the Allow and nobody
// is asked. A context a sender or receiver only states reads no chat's
// rule, a paired computer's sender never gets it, and the person's Not now
// and Don't allow stay after the move.
func TestFullToolsAllowFollowsTheProvenChatWhenItsHelperStartsAgain(t *testing.T) {
	r := fullToolsRuntime(t)
	host := r.f.other.host
	first := fullToolsChatAt(t, r, "moving-chat", "source-a")
	before := r.record(t, first.send(t, r, "before-the-move", first.context))
	if before.Actor.Chat == nil || before.Actor.fullToolsChat() != first.context {
		t.Fatal("the runtime did not record the sender's chat", before.Actor)
	}
	if r.level(t, before) {
		t.Fatal("a sender without the person's Allow read at full level")
	}
	// The receiving chat asks, naming the sender chat its message came from.
	asked := r.request(t, first.context, true)
	if asked.Outcome != msg.FullToolsOutcomePending {
		t.Fatal("the receiving chat's request", asked)
	}
	chatRule := grants.MessageFullToolsChatResource("native-agent", first.context)
	if got := r.question(t, asked.Question).Permission.Targets[0].Resource; got != chatRule {
		t.Fatal("the question names", got)
	}
	r.allow(t, asked.Question)
	if !r.level(t, before) {
		t.Fatal("the Allow did not reach the woken turn's level")
	}

	// The package update: a new helper process opens the same chat with a
	// new connection context.
	moved := fullToolsChatAt(t, r, "moving-chat", "source-b")
	if moved.context != first.context {
		t.Fatal("the move opened another chat", moved.context, first.context)
	}
	after := r.record(t, moved.send(t, r, "after-the-move", moved.context))
	if after.Actor.Context == before.Actor.Context {
		t.Fatal("the move kept its connection context")
	}
	if !r.level(t, after) {
		t.Fatal("the moved chat lost the person's Allow")
	}
	host.askFullToolsFor(t.Context(), after, r.receiving(), r.f.otherProgram)
	if out := r.request(t, moved.context, true); out.Outcome != msg.FullToolsOutcomeAllowed {
		t.Fatal("the moved chat's request", out)
	}
	for _, resource := range []string{chatRule, grants.MessageFullToolsChatResource("native-agent", "source-b")} {
		if n := r.pending(t, resource); n != 0 {
			t.Fatal("the moved chat was asked again", resource, n)
		}
	}

	// Another chat of the same program cannot send as the first chat; its
	// own messages read its own chat's rule, and it is asked about that.
	other := fullToolsChatAt(t, r, "other-chat", "source-c")
	if out := other.send(t, r, "stated-chat", first.context); out.Outcome != msg.OutcomeForbidden {
		t.Fatal("another chat sent as the first chat", out)
	}
	own := r.record(t, other.send(t, r, "own-chat", other.context))
	if r.level(t, own) {
		t.Fatal("another chat of the program read the first chat's Allow")
	}
	host.askFullToolsFor(t.Context(), own, r.receiving(), r.f.otherProgram)
	if n := r.pending(t, grants.MessageFullToolsChatResource("native-agent", other.context)); n != 1 {
		t.Fatal("another chat of the program was not asked about", n)
	}

	// A paired computer's sender never reads the chat's Allow.
	paired := &messageRecord{Actor: messageActor{Account: r.f.otherSubject.Account, Application: "native-agent", Context: first.context,
		Remote: &messageRemoteActor{PeerKey: "paired", ReturnContext: first.context}}}
	if paired.Actor.fullToolsChat() != first.context || r.level(t, paired) {
		t.Fatal("a paired computer's sender read the chat's Allow")
	}

	// Not now and Don't allow stay after the move.
	refused := fullToolsChatAt(t, r, "refused-chat", "source-d")
	r.record(t, refused.send(t, r, "refused-note", refused.context))
	notNow := r.request(t, refused.context, true)
	if notNow.Outcome != msg.FullToolsOutcomePending {
		t.Fatal(notNow)
	}
	answer(t, r.f.run.f, notNow.Question, "refuse")
	refusedMoved := fullToolsChatAt(t, r, "refused-chat", "source-e")
	held := r.record(t, refusedMoved.send(t, r, "refused-after-the-move", refusedMoved.context))
	if r.level(t, held) {
		t.Fatal("Not now read at full level after the move")
	}
	host.askFullToolsFor(t.Context(), held, r.receiving(), r.f.otherProgram)
	refusedRule := grants.MessageFullToolsChatResource("native-agent", refused.context)
	if n := r.pending(t, refusedRule) + r.pending(t, grants.MessageFullToolsChatResource("native-agent", "source-e")); n != 0 {
		t.Fatal("the person's Not now was asked again after the move", n)
	}
	subject := rwire.Subject{Account: r.f.otherSubject.Account, Program: r.f.otherProgram}
	if err := r.f.run.f.a.rights.policy.Set(subject, grants.ApplicationMessageFullToolsAction, refusedRule, false); err != nil {
		t.Fatal(err)
	}
	neverMoved := fullToolsChatAt(t, r, "refused-chat", "source-f")
	never := r.record(t, neverMoved.send(t, r, "never-after-the-move", neverMoved.context))
	if r.level(t, never) {
		t.Fatal("Don't allow read at full level after the move")
	}
	if out := r.request(t, neverMoved.context, true); out.Outcome != msg.FullToolsOutcomeNotAllowed {
		t.Fatal("Don't allow did not hold after the move", out)
	}
}
