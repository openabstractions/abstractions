//go:build windows

package main

import (
	"context"
	"errors"
	"log/slog"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// retainedAgentImageCopies names every moved-aside copy that a retained
// update or Undo needs. ok is false when a record could not be read.
func retainedAgentImageCopies(find func(setup.AgentParty) (applications.AgentUpdateResult, error)) (keep []string, ok bool) {
	for _, helper := range knownAgentHelperParties() {
		party := helper.party
		found, err := find(party)
		if err != nil {
			slog.Warn("moved helper copies stay: the {app} update record could not be read ({cause})", "component", "agent connection update", "app", party, "cause", err)
			return nil, false
		}
		if found.Outcome == applications.OutcomeUnknown && found.Intent == "" {
			continue
		}
		if found.Outcome != applications.OutcomeApplied {
			slog.Warn("moved helper copies stay: the {app} update record could not be read ({reason})", "component", "agent connection update", "app", party, "reason", found.Reason)
			return nil, false
		}
		for _, image := range found.StagedImages {
			keep = append(keep, image.Program, image.Program+".previous")
		}
	}
	return keep, true
}

// pruneMovedAgentImages removes the moved-aside helper copies that no
// retained update or Undo names. It removes nothing when a record could not
// be read.
func pruneMovedAgentImages(ctx context.Context, find func(setup.AgentParty) (applications.AgentUpdateResult, error)) {
	pruneMovedAgentImagesWith(ctx, find, setup.PruneInstalledMovedAgentImages)
}

func pruneMovedAgentImagesWith(ctx context.Context, find func(setup.AgentParty) (applications.AgentUpdateResult, error), prune func(context.Context, func(string) bool) (int, int)) {
	keep, ok := retainedAgentImageCopies(find)
	if !ok {
		return
	}
	named := func(path string) bool {
		for _, k := range keep {
			if identity.SamePathName(k, path) {
				return true
			}
		}
		return false
	}
	if removed, kept := prune(ctx, named); removed+kept > 0 {
		slog.Info("removed {removed} moved helper copies; {kept} in use or kept for an Undo stay", "component", "agent connection update", "removed", removed, "kept", kept)
	}
}

// findRetainedAgentUpdateResult reads the update record that names party's
// helper.
func findRetainedAgentUpdateResult(ctx context.Context, party setup.AgentParty) (applications.AgentUpdateResult, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return applications.AgentUpdateResult{}, err
	}
	found, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).FindAgentUpdate(applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-" + string(party) + "-integration"}}})
	if err != nil {
		return applications.AgentUpdateResult{}, errors.Join(errors.New("update record unavailable"), err)
	}
	return found, nil
}
