//go:build windows

package main

import (
	"context"
	"testing"
	"time"
)

// A retried step takes a share of the time left, so a step that never
// succeeds leaves time for the steps after it.
func TestStepContextLeavesTimeForLaterSteps(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Skip("the test run has no deadline")
	}
	parent, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	step, stop := stepContext(parent)
	defer stop()
	got, ok := step.Deadline()
	if !ok {
		t.Fatal("the step has no deadline")
	}
	if left, share := time.Until(deadline), time.Until(got); share > left/stepShare+left/100 || share <= 0 {
		t.Fatalf("the step may take %v of the %v left; want at most a 1/%d share", share, left, stepShare)
	}
	open, stopOpen := stepContext(t.Context())
	defer stopOpen()
	if _, ok := open.Deadline(); ok {
		t.Fatal("a caller without a deadline gave the step one")
	}
}

// TestChosenContext: the chat the sender means comes before the latest chat
// of the receiver's program, and that one before any other.
func TestChosenContext(t *testing.T) {
	choice := func(program, context string) any { return map[string]any{"Program": program, "Context": context} }
	out := map[string]any{"choices": []any{choice("app:other", "other"), choice("app:receiver", "latest"), choice("app:receiver", "open")}}
	for meant, want := range map[string]string{"": "latest", "open": "open", "gone": "latest"} {
		if got := chosenContext(out, "receiver", meant); got != want {
			t.Fatalf("meant %q: chose %q, want %q", meant, got, want)
		}
	}
	if got := chosenContext(out, "unknown", ""); got != "other" {
		t.Fatalf("no choice of the receiver: chose %q", got)
	}
}

func TestCountBodyCountsEachDelivery(t *testing.T) {
	const body = "Install check: waiting across the update for opencode 1a2b3c4d"
	page := map[string]any{"cursor": "c2", "messages": []any{
		map[string]any{"header": map[string]any{"message_id": "m1"}, "body": body},
		map[string]any{"header": map[string]any{"message_id": "m2"}, "body": "other"},
	}}
	if got := countBody(page, body); got != 1 {
		t.Fatalf("one delivery counted %d times", got)
	}
	twice := map[string]any{"messages": []any{page["messages"].([]any)[0], map[string]any{"Body": body}}}
	if got := countBody(twice, body); got != 2 {
		t.Fatalf("a repeated delivery counted %d times", got)
	}
}
