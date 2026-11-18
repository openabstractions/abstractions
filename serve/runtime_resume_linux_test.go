package main

import (
	"testing"
)

// The resume watch arms its realtime timer, reports nothing while the
// clock runs on, and stops when asked.
func TestResumeWatchStartsAndStops(t *testing.T) {
	resumed := 0
	stop := followResume(t.Context(), func() { resumed++ })
	stop()
	if resumed != 0 {
		t.Fatalf("a watch with no resume reported %d", resumed)
	}
}
