//go:build !windows

package runtimehost

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestContainmentUnavailable(t *testing.T) {
	// Start requires the caller's force limit before it reaches launch; this
	// test's own deadline is that limit.
	force := time.Minute
	if deadline, ok := t.Deadline(); ok && time.Until(deadline) > 0 {
		force = time.Until(deadline)
	}
	h, err := Start(context.Background(), Options{Executable: "/unavailable/openabstractions", ForceTimeout: force})
	if h != nil || err == nil || !strings.Contains(err.Error(), "containment is not implemented") {
		t.Fatal(h, err)
	}
}
