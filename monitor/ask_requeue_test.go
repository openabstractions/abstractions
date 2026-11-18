package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
)

// An answer that runs on after its window closed and ends unsent opens no
// Panel window. A question that still waits is shown again once as a
// question window; a question that ended or was answered elsewhere shows
// nothing.
func TestAnAnswerEndedUnsentAfterItsWindowClosedIsShownAgain(t *testing.T) {
	record := askclient.RecordMetadata{ID: "question-1", Key: asks.FirstUseKey, Asked: "2026-12-28T09:00:00Z"}
	cases := []struct {
		name  string
		end   presentResult
		again bool
	}{
		{"deferred", presentResult{Outcome: presentDeferred}, true},
		{"unavailable", presentResult{Outcome: presentUnavailable}, true},
		{"changed", presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict}, true},
		{"ended", presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeUnknown}, false},
		{"answered elsewhere", presentResult{Outcome: presentStale, Stale: askclient.OperatorDecisionOutcomeConflict, Recorded: "deny"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			announcer := newTrayAnnouncer()
			fresh := announcer.update([]askclient.RecordMetadata{record})
			if len(fresh) != 1 {
				t.Fatalf("the question was not announced: %v", fresh)
			}
			later := make(chan presentResult, 1)
			present := func(context.Context, askclient.RecordMetadata) presentResult {
				return presentResult{Later: later}
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			if !presentFresh(ctx, fresh, present, announcer, func() { t.Error("a Panel window opened after the window closed") }) {
				t.Fatal("presentation ended")
			}
			if again := announcer.update([]askclient.RecordMetadata{record}); len(again) != 0 {
				t.Fatalf("a question whose answer still runs was announced again: %v", again)
			}
			ended := make(chan presentResult, 1)
			ended <- c.end
			later <- c.end
			// A second follower of the same end, waited for, counts what the
			// follower does.
			requeued := 0
			<-followPendingSave(ctx, presentResult{Later: ended}, pendingSaveFollow{requeue: func() { requeued++ }})
			if want := map[bool]int{true: 1, false: 0}[c.again]; requeued != want {
				t.Fatalf("requeued %d times, want %d", requeued, want)
			}
			if !c.again {
				return
			}
			select {
			case <-announcer.requeue.Woken():
			case <-t.Context().Done():
				t.Fatal("the presenter loop was not woken")
			}
			if !announcer.forgetRequeued() {
				t.Fatal("nothing was requeued")
			}
			if again := announcer.update([]askclient.RecordMetadata{record}); len(again) != 1 || again[0].ID != record.ID {
				t.Fatalf("the question was not announced again: %v", again)
			}
			if announcer.forgetRequeued() {
				t.Fatal("the question came back a second time for one answer")
			}
			if again := announcer.update([]askclient.RecordMetadata{record}); len(again) != 0 {
				t.Fatalf("the question was announced again by itself: %v", again)
			}
		})
	}
}
