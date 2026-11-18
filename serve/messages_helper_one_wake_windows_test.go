//go:build windows

package main

import (
	"testing"
)

// A helper whose wake does not answer holds only its own messages, one wake
// at a time. Three messages go to three closed chats of the example
// integration, whose helper answers its startup and leaves each wake
// unanswered until the test lets it go. Each progress pass of the waiting
// records starts no second wake; the waiting records are handed back to the
// progress loop when the running wake has its answer, and the next one wakes.
func TestSlowHelperWakesOneChatAtATime(t *testing.T) {
	f, first, _ := newNoTurnWakeFlow(t, "")
	hold, held := make(chan struct{}), make(chan struct{}, 8)
	f.helper.mu.Lock()
	f.helper.hold, f.helper.held = hold, held
	f.helper.mu.Unlock()
	// The progress loop's signal, as its subscriber holds it.
	f.store.progress.mu.Lock()
	f.store.progress.wake = make(chan struct{}, 1)
	f.store.progress.mu.Unlock()

	keys := []string{first}
	for i, chat := range []string{"chat-2", "chat-3"} {
		key, _, _ := f.sendIn(i+1, f.newChat(chat))
		keys = append(keys, key)
	}
	pass := func(key string) {
		t.Helper()
		r, err := f.store.readRecord(f.run.ctx, key)
		if err != nil || r == nil {
			t.Fatal(r, err)
		}
		due := messageProgressDeadlines{answer: map[messageExpiryIdentity]int64{}, forward: map[messageExpiryIdentity]int64{}, retry: map[messageExpiryIdentity]messageProgressRetry{},
			verify: map[messageExpiryIdentity]messageProgressRetry{}, forwardRetry: map[messageExpiryIdentity]int{}, waitingStart: map[messageExpiryIdentity]string{}}
		if err := f.h.reconcileMessageChanges(f.run.ctx, []messagePointer{{Key: key, Token: r.Token}}, &due, map[messageExpiryIdentity]int{}); err != nil {
			t.Fatalf("a pass of %s: %v", key, err)
		}
	}
	queued := func(key string) bool {
		r, err := f.store.readRecord(f.run.ctx, key)
		if err != nil || r == nil {
			t.Fatal(r, err)
		}
		f.store.progress.mu.Lock()
		defer f.store.progress.mu.Unlock()
		_, ok := f.store.progress.records[messageExpiryIdentity{key, r.Token}]
		return ok
	}
	woken := map[string]bool{}
	for round := range keys {
		for range 3 {
			for _, key := range keys {
				if !woken[key] {
					pass(key)
				}
			}
		}
		select {
		case <-held:
		case <-t.Context().Done():
			t.Fatalf("round %d: no wake reached the helper", round)
		}
		if got := len(f.helper.calls()); got != round+1 {
			t.Fatalf("round %d: the helper had %d wakes, want %d", round, got, round+1)
		}
		// The wake running names one of the waiting chats.
		running := ""
		for _, key := range keys {
			if r, _ := f.store.readRecord(f.run.ctx, key); r != nil && r.Start != nil && r.Start.State == "unknown" && !woken[key] {
				if r.Start.Attempt != "" && f.h.startInFlight(r.Start.Attempt) {
					running = key
				}
			}
		}
		if running == "" {
			t.Fatalf("round %d: no claimed start runs", round)
		}
		woken[running] = true
		f.store.progress.mu.Lock()
		f.store.progress.records = nil
		f.store.progress.mu.Unlock()
		hold <- struct{}{}
		f.h.messageStarts.wait()
		// Every record that waited behind the wake is handed back.
		for _, key := range keys {
			if !woken[key] && !queued(key) {
				t.Fatalf("round %d: message %s was not handed back to the progress loop", round, key)
			}
		}
	}
}

// startInFlight reports whether the attempt's start task still runs.
func (h *applicationsHost) startInFlight(attempt string) bool {
	_, ok := h.messageStartsInFlight.Load(attempt)
	return ok
}
