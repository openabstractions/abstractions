package main

import (
	"context"
	"testing"
	"time"
)

// The work a Connect press starts after its answer outlives the press's
// call budget: a press whose call ran out still saves the app's settings,
// and the work ends with the runtime.
func TestTheSavingAfterAPressOutlivesTheCallBudget(t *testing.T) {
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	h := &applicationsHost{ctx: lifetime}
	press, end := context.WithDeadline(t.Context(), time.Now())
	defer end()
	<-press.Done()
	after, cancel := h.afterPress(press)
	defer cancel()
	if _, dated := after.Deadline(); dated || after.Err() != nil {
		t.Fatalf("the saving after the press ended with the press's budget: %v", after.Err())
	}
	stop()
	<-after.Done()
}
