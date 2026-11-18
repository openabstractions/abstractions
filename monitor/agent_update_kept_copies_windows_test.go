//go:build windows

package main

import (
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// While no integrations folder carries a helper, as during its package's own
// update, the update record still names the copies its Undo needs.
func TestARecordedUpdateKeepsItsCopiesWhileAPackageIsMissing(t *testing.T) {
	saved := agentHelperServed
	agentHelperServed = func(string) bool { return false }
	t.Cleanup(func() { agentHelperServed = saved })
	keep, ok := retainedAgentImageCopies(func(party setup.AgentParty) (applications.AgentUpdateResult, error) {
		if party != "claude" {
			return applications.AgentUpdateResult{Outcome: applications.OutcomeUnknown}, nil
		}
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "update",
			StagedImages: []applications.AgentUpdateImage{{Program: "claude-copy"}}}, nil
	})
	if !ok || !slices.Contains(keep, "claude-copy") {
		t.Fatalf("kept %v, read %v", keep, ok)
	}
}
