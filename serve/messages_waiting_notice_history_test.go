package main

import (
	"context"
	"testing"

	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// An account on preview .4 has a waiting notice open, posted in the
// runtime's name, when the update comes. The .4 records are written by the
// runtime-named path, whose code (messages_notifications.go,
// messages_notification_failure.go and the Asks notification book) is
// unchanged from .4 (7641e3c4e0) up to the sender-named notice.
func TestWaitingNoticeFromPreview4SurvivesTheUpdate(t *testing.T) {
	ctx := context.Background()
	h, _, actor, q := runtimeNamedNoticeFixture(t)
	actor.Context = "chat-1"
	if result := h.messages.accept(ctx, actor, "native-target", q, false, ""); result.Outcome != msg.OutcomeSent {
		t.Fatal(result)
	}
	key := h.messages.key(actor, q.IdempotencyKey)
	r, _ := h.messages.readRecord(ctx, key)
	if err := h.progressMessageNotifications(ctx, key, r); err != nil {
		t.Fatal(err)
	}
	live := func() []awire.NotificationRecord {
		t.Helper()
		rows, _, err := h.messageNotices.book.NotificationHistory()
		if err != nil {
			t.Fatal(err)
		}
		var out []awire.NotificationRecord
		for _, row := range rows {
			if row.State == awire.NotificationStatePosted {
				out = append(out, row)
			}
		}
		return out
	}
	if got := live(); len(got) != 1 || got[0].Program != h.messageNotices.rights.self().Program {
		t.Fatalf(".4 did not leave one runtime-named notice: %+v", got)
	}

	// The update: new notices are written in the sender's form.
	newWaitingNoticeProfile = senderNoticeProfile
	r, _ = h.messages.readRecord(ctx, key)
	if err := h.progressMessageNotifications(ctx, key, r); err != nil {
		t.Fatal(err)
	}
	got := live()
	if len(got) != 1 || got[0].Program != actor.Program {
		t.Fatalf("after the update the chat has %d live notices, want one from the sender: %+v", len(got), got)
	}
	if state, err := h.messages.currentState(ctx, key, r); err != nil || state.Refused || messageTerminal(state.TaskState) {
		t.Fatalf("the unread question is no longer waiting for its receiver: %+v %v", state, err)
	}

	// Answering ends the notice once.
	if err := h.messages.transitionState(ctx, key, r, "complete"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r, _ = h.messages.readRecord(ctx, key)
		if err := h.progressMessageNotifications(ctx, key, r); err != nil {
			t.Fatal(err)
		}
	}
	if got := live(); len(got) != 0 {
		t.Fatalf("an answered question leaves live notices: %+v", got)
	}
	rows, _, _ := h.messageNotices.book.NotificationHistory()
	if len(rows) != 2 {
		t.Fatalf("the question was noticed %d times, want the .4 notice and one sender notice", len(rows))
	}
}
