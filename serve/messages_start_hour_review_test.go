package main

import (
	"context"
	"testing"
	"time"
)

// A start that ended without a final answer and runs again still counts
// against the receiver's hourly starts: with one start an hour, the
// receiver's program is launched once within the hour, however many times
// the message's start comes due.
func TestReviewRetriedStartCountsAgainstTheReceiverHour(t *testing.T) {
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	allowMessageStartFixture(t, h, key, r)
	// The person set one start an hour; the standard is no limit.
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Receiver: true, PerHour: 1}, nil
	}
	settings, err := h.readMessageStartSettings(context.Background(), "receiver")
	if err != nil || settings.PerHour != 1 {
		t.Fatalf("fixture settings %+v %v", settings, err)
	}
	if err := h.progressMessageStartSettled(context.Background(), key, r); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		current, err := h.messages.readRecord(context.Background(), key)
		if err != nil || current.Start == nil {
			t.Fatalf("%+v %v", current, err)
		}
		// The program started before has ended; the start comes due.
		if !h.directory.lock(context.Background()) {
			t.Fatal("lock")
		}
		delete(h.directory.attempts, "receiver")
		h.directory.unlock()
		later := time.UnixMilli(max(current.Start.Again, time.Now().UnixMilli())).Add(time.Second)
		h.messages.now = func() time.Time { return later }
		_ = h.progressMessageStartSettled(context.Background(), key, current)
	}
	if got := calls.Load(); got > 1 {
		t.Fatalf("the receiver's program was launched %d times within one hour with one start an hour allowed", got)
	}
}
