package main

import (
	"context"
	"errors"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

func postAgentConnectionCompletion(ctx context.Context, result applications.AgentUpdateResult) error {
	// The runtime posts the one "Connections updated" notification after it
	// observes Ready; the controller consumes Ready only.
	if result.Outcome != applications.OutcomeApplied || result.Reason != "updated" || result.Phase == nil || *result.Phase != applications.AgentUpdatePhaseReady || result.ReadyUnixMs == nil || *result.ReadyUnixMs <= 0 {
		return errors.New("connection update has no native Ready evidence")
	}
	return nil
}
