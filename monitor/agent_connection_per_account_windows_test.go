//go:build windows

package main

import (
	"context"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// A 0.9.0 PC's helper copy in agent-integrations reads "update" against the
// installed helper. The update batch stages no copy: the copy
// keeps its enrollment, and with it the app's on/off state, permissions and
// any waiting update record, until the installed helper holds the
// enrollment. The batch reads every party and stops on none of them.
func TestPerAccountHelperStaysUntilItsSuccessorHoldsTheEnrollment(t *testing.T) {
	asked := map[setup.AgentParty]bool{}
	err := ownedAgentConnectionUpdatesWith(context.Background(), &servicePanel{}, func(_ context.Context, party setup.AgentParty) (string, string) {
		asked[party] = true
		return "update", "0123"
	})
	if err != nil {
		t.Fatalf("a per-account copy stopped the batch: %v", err)
	}
	if len(asked) != len(agentHelperParties()) {
		t.Fatalf("parties read %v", asked)
	}
}
