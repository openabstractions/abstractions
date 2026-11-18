//go:build windows && !panel

package main

import (
	"slices"
	"testing"
)

// A requeued question whose claim finds the slot busy, as while another
// question window or a Panel handoff holds it, or the runtime unavailable,
// stays first in line and is claimed by its id once the loop claims again. A
// claim that showed it lets it go.
func TestARequeuedQuestionWaitsForABusySlot(t *testing.T) {
	requeue := newQuestionRequeue()
	requeue.add("question-1")
	requeue.add("question-2")
	exact, again := nextRequeued(nil, requeue)
	if exact != "question-1" {
		t.Fatalf("claimed %q first", exact)
	}
	for _, state := range []leaseState{leaseBusy, leaseUnavailable} {
		again = keepRequeued(again, exact, state)
		exact, again = nextRequeued(again, requeue)
		if exact != "question-1" || !slices.Equal(again, []string{"question-2"}) {
			t.Fatalf("after state %d: claimed %q, waiting %v", state, exact, again)
		}
	}
	again = keepRequeued(again, exact, leaseShown)
	exact, again = nextRequeued(again, requeue)
	if exact != "question-2" || len(again) != 0 {
		t.Fatalf("after the window showed: claimed %q, waiting %v", exact, again)
	}
	again = keepRequeued(again, exact, leaseShown)
	if exact, _ = nextRequeued(again, requeue); exact != "" {
		t.Fatalf("a shown question came back by itself: %q", exact)
	}
}
