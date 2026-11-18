//go:build windows

package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/runtime/readyhint"
)

// An open chat's helper is parked while the update moves its file away and
// places the new one, and it makes no call. The runtime publishes its ready
// signal again when the enrollment follows the placed file. A helper of .48
// and today's arm the readiness watch, prove the runtime and admit again on
// each pulse in the same way: the parked helper starts its successor from the
// new file, the successor opens the chat, and the waiting message arrives
// once. Neither the person nor the chat calls in between.
func TestParkedHelperReturnsOnTheEnrollmentPulse(t *testing.T) {
	l := newLiveReplace(t)
	l.send(t, "parked-pulse-question")
	ctx, cancel := context.WithDeadline(t.Context(), testWaitDeadline(t))
	defer cancel()
	arm := func() (<-chan struct{}, func() error) {
		changed, stop, err := readyhint.WatchRuntimeReady(ctx, l.m.endpoint)
		if err != nil {
			t.Fatal(err)
		}
		return changed, stop
	}
	t.Cleanup(func() { _ = readyhint.RetireRuntimeReady(context.WithoutCancel(ctx), l.m.endpoint) })
	started, stopStarted := arm()
	stopPublication := publishRuntimeReady(t.Context(), l.m.endpoint, l.m.run.d, func(err error) { t.Error(err) })
	t.Cleanup(stopPublication)
	if _, ok := <-started; !ok {
		t.Fatal("the runtime published no ready signal at its start")
	}
	_ = stopStarted()
	data := l.moveAside(t)
	// The helper parks: it arms the watch before its last refused admission,
	// so a pulse from here on wakes it.
	changed, stop := arm()
	l.place(t, data)
	var instance string
	for {
		if _, ok := <-changed; !ok {
			_ = stop()
			t.Fatal("the parked helper got no ready pulse after the enrollment followed the placed file")
		}
		_ = stop()
		changed, stop = arm()
		apps, messages := l.m.helper(t, l.m.program)
		change, err := movedHelperAnnounce(apps, l.chat)
		if err != nil || change.Outcome != wire.ApplicationOutcomeApplied {
			continue
		}
		opened, err := messages.InboxOpen(change.Instance, l.chat, "")
		if err != nil || opened.Outcome != msg.OutcomeOpened {
			continue
		}
		instance = change.Instance
		page, err := messages.Wait(instance, l.chat, msg.ViewBody, "", "", 0)
		if err != nil || len(page.Messages) != 1 || page.Messages[0].IdempotencyKey != "parked-pulse-question" {
			t.Fatalf("the successor's wait: %+v %v", page, err)
		}
		break
	}
	_ = stop()
	if n := l.asked.Load(); n != 0 {
		t.Fatalf("the runtime asked %d times", n)
	}
}
