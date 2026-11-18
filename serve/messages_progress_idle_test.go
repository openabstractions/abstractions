package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A native worker must not read retained rows after its acceptance batch
// settles, even when there are many more rows on the same live roster.
func TestMessageProgressIdleWorkDoesNotScaleWithRetainedMessages(t *testing.T) {
	for _, notes := range []int{4, 40} {
		h, _, _, _, _ := messagesStartProgressFixture(t)
		messagesProgressSends(t, h, msg.KindNote, notes)
		passes := startMessagesSubscriberFixture(t, h, false)
		if got := waitMessagesSubscriberPass(t, passes); got != notes+1 {
			t.Fatal("initial accepted receipts", notes, got)
		}
		expectMessagesSubscriberIdle(t, passes)
	}
}

// A settled question to a running receiver is skipped while nothing changes.
// When the receiver's presence lapses, the next tick takes the start path and
// asks for startup consent; the lapse moves the store's change count instead
// of waiting for the settle interval.
func TestMessageProgressPresenceLapseReachesSettledStartNextTick(t *testing.T) {
	h, _, _, calls, _ := messagesStartProgressFixture(t)
	messagesProgressSends(t, h, msg.KindQuestion, 3)
	var consents atomic.Int32
	h.messageRights.firstUse = func(_ context.Context, _ rights.Subject, _ func() asks.Publisher, action, _ string) string {
		if action == grants.ApplicationMessageStartAction {
			consents.Add(1)
		}
		return "pending-native-person-question"
	}
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return defaultMessageStartSettings(), nil
	}
	receiver := rights.Subject{Account: h.messageRights.owner, Program: h.directory.descriptors["receiver"].Program}
	h.directory.instances["running"] = applicationLease{application: "receiver", owner: receiver, session: "fixture", deadline: time.Now().Add(time.Hour)}
	var reports []error
	h.ctx, h.report = t.Context(), func(err error) { reports = append(reports, err) }
	stop := h.followMessageChanges(t.Context())
	defer stop()
	for range 3 {
		if failing := h.messageProgressTick(""); failing != "" {
			t.Fatal("settling pass failed", failing, reports)
		}
	}
	if calls.Load() != 0 || consents.Load() != 0 {
		t.Fatal("running receiver started", calls.Load(), consents.Load())
	}
	before := h.messages.changes.Load()
	if !h.directory.lock(t.Context()) {
		t.Fatal("directory lock")
	}
	lease := h.directory.instances["running"]
	lease.deadline = time.Now().Add(-time.Second)
	h.directory.instances["running"] = lease
	h.directory.expireLocked()
	h.directory.unlock()
	// The directory's recheck publishes the change on its own goroutine.
	for i := 0; h.messages.changes.Load() == before; i++ {
		if i == 500 {
			t.Fatal("presence lapse did not advance the message store")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if failing := h.messageProgressTick(""); failing != "" {
		t.Fatal("pass after lapse failed", failing, reports)
	}
	if consents.Load() == 0 {
		t.Fatal("lapsed receiver's start was not reached on the next tick")
	}
}
