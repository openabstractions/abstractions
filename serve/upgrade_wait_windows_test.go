//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"
	"time"
)

// An update's wait ends with its deadline: once the deadline has passed,
// every wait is zero, also when the caller computed a negative one.
func TestUpgradeWaitIsNeverNegative(t *testing.T) {
	past, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	for _, maximum := range []time.Duration{-time.Hour, -time.Millisecond, 0, time.Hour} {
		if got := oasetup.UpgradeWait(past, maximum); got != 0 {
			t.Errorf("a passed deadline and maximum %v give a wait of %v", maximum, got)
		}
	}
	if got := oasetup.UpgradeWait(context.Background(), -time.Millisecond); got != 0 {
		t.Errorf("no deadline and a negative maximum give a wait of %v", got)
	}
	if got := oasetup.WaitMilliseconds(-5 * time.Millisecond); got != 0 {
		t.Errorf("a wait of -5 ms reaches Windows as %d ms", got)
	}
	if got := oasetup.WaitMilliseconds(1500 * time.Millisecond); got != 1500 {
		t.Errorf("a wait of 1.5 s reaches Windows as %d ms", got)
	}
}
