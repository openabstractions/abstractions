package main

import (
	"context"
	"testing"
	"time"

	awire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func waitingNoticeFromSender(t *testing.T, permit bool) (*applicationsHost, messageActor) {
	t.Helper()
	ctx := context.Background()
	h, _, actor, request := messagesNoticeFixture(t)
	if !permit {
		sender := rights.Subject{Account: actor.Account, Program: actor.Program}
		if err := h.messageNotices.rights.policy.Revoke(sender, notificationPostAction, notificationPostResource); err != nil {
			t.Fatal(err)
		}
	}
	if result := h.messages.accept(ctx, actor, "native-target", request, false, ""); result.Outcome != msg.OutcomeSent {
		t.Fatal(result)
	}
	key := h.messages.key(actor, request.IdempotencyKey)
	r, _ := h.messages.readRecord(ctx, key)
	if err := h.progressMessageNotifications(ctx, key, r); err != nil {
		t.Fatal(err)
	}
	r, _ = h.messages.readRecord(ctx, key)
	if r.WaitingNotice == nil || !r.WaitingNotice.fromSender() || !r.WaitingNotice.Settled {
		t.Fatalf("the waiting notice is not a settled sender notice: %+v", r.WaitingNotice)
	}
	return h, actor
}

func TestWaitingNoticeNamesTheSender(t *testing.T) {
	h, actor := waitingNoticeFromSender(t, true)
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	if rows[0].Program != actor.Program || rows[0].Request.Title != "Waiting for an answer" {
		t.Fatalf("posted as %q, want the sender %q", rows[0].Program, actor.Program)
	}
}

func TestWaitingNoticeWithoutSenderRightPostsNothing(t *testing.T) {
	h, _ := waitingNoticeFromSender(t, false)
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil || len(rows) != 0 {
		t.Fatalf("a sender without the notification right posted %+v (%v)", rows, err)
	}
}

func TestSecondWaitingMessageReplacesTheNotice(t *testing.T) {
	ctx := context.Background()
	h, now, actor, request := messagesNoticeFixture(t)
	for i, key := range []string{"first", "second"} {
		q := request
		q.IdempotencyKey, q.Body = key, key
		q.AnswerByUnixMs = now.Add(30*time.Minute).UnixMilli() + int64(i)
		if result := h.messages.accept(ctx, actor, "native-target", q, false, ""); result.Outcome != msg.OutcomeSent {
			t.Fatal(result)
		}
		k := h.messages.key(actor, q.IdempotencyKey)
		r, _ := h.messages.readRecord(ctx, k)
		if err := h.progressMessageNotifications(ctx, k, r); err != nil {
			t.Fatal(err)
		}
	}
	rows, _, err := h.messageNotices.book.NotificationHistory()
	if err != nil {
		t.Fatal(err)
	}
	live := 0
	for _, row := range rows {
		if row.State == awire.NotificationStatePosted {
			live++
		}
	}
	if len(rows) != 2 || live != 1 {
		t.Fatalf("two waiting messages in one chat leave %d notices, %d live; want one live", len(rows), live)
	}
}
