package main

import (
	"context"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// Read in one phase: a page a
// Wait answered to a process is read; that process's next Wait commits it
// with or without after, and the header rule leaves it out of the count. A
// page whose process ended is offered again to the next one.
func TestMessagesReadOnceAnsweredPageCommitsOrIsOfferedAgain(t *testing.T) {
	s, now, sender, request := messagesStoreFixture(t)
	ctx := context.Background()
	if out := s.accept(ctx, sender, "receiver", request, false, ""); out.Outcome != msg.OutcomeSent {
		t.Fatal(out)
	}
	helper := identity.Process{PID: 41, StartTime: now.Add(-time.Minute), Generation: 1}
	restarted := identity.Process{PID: 42, StartTime: *now, Generation: 1}
	first, second := messageDeliveryOwner("s", "i", helper), messageDeliveryOwner("s", "j", restarted)
	wait := func(owner string) msg.Page {
		t.Helper()
		allowed := messagesPermitted(t, s, sender, "receiver", request.Context)
		page, _ := s.deliveryPage(ctx, sender.Account, "receiver", request.Context, owner, "", true, allowed, nil)
		if page.Outcome != msg.OutcomePage {
			t.Fatal(page)
		}
		s.markAnswered(ctx, sender.Account, "receiver", request.Context, page.Cursor, owner)
		return page
	}
	unread := func(p identity.Process) int {
		return 1 - len(s.readOnNextWait(ctx, sender.Account, "receiver", request.Context, messageOwnerProcess(p)))
	}
	if unread(helper) != 1 {
		t.Fatal("an unanswered message is unread")
	}
	if page := wait(first); len(page.Messages) != 1 {
		t.Fatal("the first Wait returns the message", page)
	}
	if unread(helper) != 0 || unread(restarted) != 1 {
		t.Fatal("the answering process read it; any other process has not")
	}
	key := s.key(sender, request.IdempotencyKey)
	if record, err := s.readRecord(ctx, key); err != nil || !s.handedToReceiver(ctx, key, record.Token) {
		t.Fatal("an answered body counts as handed at expiry", err)
	}
	// The helper is killed and restarted: its successor is offered the page again.
	if page := wait(second); len(page.Messages) != 1 {
		t.Fatal("a page whose process ended is offered again", page)
	}
	// The successor's next Wait commits the page without after.
	if page := wait(second); len(page.Messages) != 0 {
		t.Fatal("the next Wait commits the answered page", page)
	}
	if record, err := s.readRecord(ctx, key); err != nil || record == nil || !record.Acked {
		t.Fatal("the committed message is acknowledged", record, err)
	}
}

// A page another live process of the chat has seen wakes nobody; once that
// process ends, the page wakes the chat again.
func TestMessagesSeenByLiveTurnWakesNobody(t *testing.T) {
	s, now, sender, request := messagesStoreFixture(t)
	ctx := context.Background()
	if out := s.accept(ctx, sender, "receiver", request, false, ""); out.Outcome != msg.OutcomeSent {
		t.Fatal(out)
	}
	reader := identity.Process{PID: 51, StartTime: now.Add(-time.Minute), Generation: 1}
	owner := messageDeliveryOwner("s", "i", reader)
	allowed := messagesPermitted(t, s, sender, "receiver", request.Context)
	page, _ := s.deliveryPage(ctx, sender.Account, "receiver", request.Context, owner, "", true, allowed, nil)
	if page.Outcome != msg.OutcomePage || len(page.Messages) != 1 {
		t.Fatal(page)
	}
	s.markAnswered(ctx, sender.Account, "receiver", request.Context, page.Cursor, owner)
	key := s.key(sender, request.IdempotencyKey)
	record, err := s.readRecord(ctx, key)
	if err != nil || record == nil {
		t.Fatal(record, err)
	}
	seen := func(alive bool) bool {
		live := func(process string) bool { return alive && process == messageOwnerProcess(reader) }
		return s.seenByLiveTurn(ctx, sender.Account, "receiver", request.Context, live)[messagePointerIdentity(messagePointer{Key: key, Token: record.Token})]
	}
	if !seen(true) {
		t.Fatal("a page a live turn has seen still wakes the chat")
	}
	if seen(false) {
		t.Fatal("a page whose turn ended wakes nobody")
	}
}
