//go:build windows

package main

import (
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// heldMessageQuestions lists the pending permission questions for resource.
func heldMessageQuestions(t *testing.T, f *messagesObserveRun, resource string) []string {
	t.Helper()
	records, _, err := f.run.f.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, record := range records {
		if record.Pending() && messagePermissionRecord(f.run.f.a.rights.owner, record, resource) {
			ids = append(ids, record.ID)
		}
	}
	return ids
}

// heldMessagesFixture is messagesObserveFixture with the first-use answer
// reader the runtime wires beside its question admission.
func heldMessagesFixture(t *testing.T) *messagesObserveRun {
	t.Helper()
	f := messagesObserveFixture(t, true)
	f.reader.host.messageRights.firstUseAnswered = f.run.f.a.firstUseAnswered
	return f
}

// heldMessageWithoutQuestion sends a message that waits for the person and
// answers its question with option, which leaves the message held with no
// open question.
func heldMessageWithoutQuestion(t *testing.T, f *messagesObserveRun, option string) {
	t.Helper()
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	held, err := sender.Send(instance, "source", messagesStateRequest(f, "held-at-start", msg.KindNote))
	if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
		t.Fatal(held, err)
	}
	ids := heldMessageQuestions(t, f, "app:other-agent")
	if len(ids) != 1 {
		t.Fatal("one question for the held message", ids)
	}
	if _, _, err := f.run.f.a.book.AnswerApplication(ids[0], option); err != nil {
		t.Fatal(err)
	}
	if ids := heldMessageQuestions(t, f, "app:other-agent"); len(ids) != 0 {
		t.Fatal("the answered question is still open", ids)
	}
}

// TestHeldMessageAnsweredNotNowStaysAnsweredAtTheNextStart: a question the
// person answered with Not now is not asked again by a start.
func TestHeldMessageAnsweredNotNowStaysAnsweredAtTheNextStart(t *testing.T) {
	previous := firstUseRefuseInterval
	firstUseRefuseInterval = 0
	t.Cleanup(func() { firstUseRefuseInterval = previous })
	f := heldMessagesFixture(t)
	heldMessageWithoutQuestion(t, f, "refuse")
	f.reader.host.askHeldMessagesAtStart(f.run.ctx)
	if ids := heldMessageQuestions(t, f, "app:other-agent"); len(ids) != 0 {
		t.Fatal("the start asked again after Not now", ids)
	}
}

// TestHeldMessageWhoseQuestionExpiredIsAskedAtTheNextStart: a message whose
// question expired unanswered gets exactly one question when the runtime
// starts again, and a second start pass joins it.
func TestHeldMessageWhoseQuestionExpiredIsAskedAtTheNextStart(t *testing.T) {
	f := heldMessagesFixture(t)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	held, err := sender.Send(instance, "source", messagesStateRequest(f, "held-at-start", msg.KindNote))
	if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
		t.Fatal(held, err)
	}
	book := f.run.f.a.book
	if err := book.SetPendingLifetime(time.Nanosecond); err != nil {
		t.Fatal(err)
	}
	// The start's own question write removes the expired one.
	f.reader.host.askHeldMessagesAtStart(f.run.ctx)
	if err := book.SetPendingLifetime(asks.DefaultPendingLifetime); err != nil {
		t.Fatal(err)
	}
	if ids := heldMessageQuestions(t, f, "app:other-agent"); len(ids) != 1 {
		t.Fatal("the start asks once for the held message", ids)
	}
	f.reader.host.askHeldMessagesAtStart(f.run.ctx)
	if ids := heldMessageQuestions(t, f, "app:other-agent"); len(ids) != 1 {
		t.Fatal("a second start joins the open question", ids)
	}
}

// TestHeldMessageUnderNeverStaysSilentAtTheNextStart: a saved Never keeps the
// start from asking about the held message.
func TestHeldMessageUnderNeverStaysSilentAtTheNextStart(t *testing.T) {
	previous := firstUseRefuseInterval
	firstUseRefuseInterval = 0
	t.Cleanup(func() { firstUseRefuseInterval = previous })
	f := heldMessagesFixture(t)
	heldMessageWithoutQuestion(t, f, "never")
	f.reader.host.askHeldMessagesAtStart(f.run.ctx)
	if ids := heldMessageQuestions(t, f, "app:other-agent"); len(ids) != 0 {
		t.Fatal("a saved Never was asked again at start", ids)
	}
}
