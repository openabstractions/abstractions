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
