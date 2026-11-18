package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The runtime reads a busy refusal as a wait and any other unavailable
// answer, an older helper's included, as a turn that may have started.
func TestIntegrationWakeBusyIsAWait(t *testing.T) {
	for _, c := range []struct {
		reason string
		busy   bool
	}{{"unavailable:busy", true}, {"unavailable", false}, {"unavailable:other", false}} {
		text := applications.EncodeHostActivationResult(&applications.HostActivationResult{Outcome: applications.HostActivationOutcomeUnavailable, Reason: c.reason})
		if got := integrationWakeResult(text, "i"); got.Busy != c.busy || got.Unsupported {
			t.Fatalf("%q read as %+v", c.reason, got)
		}
	}
}
