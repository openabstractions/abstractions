package main

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
	"golang.org/x/sys/windows"
)

// An update an earlier install left staged, answered or still waiting for
// its answer, is settled at the first pass and the pass reads the other
// party. While its staged copy is held the update waits and the other
// parties are still read; a later pass settles it.
func TestAnEarlierStagedUpdateIsSettledAndThePassGoesOn(t *testing.T) {
	for _, reason := range []string{"update_ready", "permission_pending"} {
		t.Run(reason, func(t *testing.T) {
			staged := applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "earlier-" + reason, Reason: reason,
				StagedImages: []applications.AgentUpdateImage{{Application: "oa-claude-integration", Program: "claude-stage", FileKey: "k"}}}
			settled, held := false, true
			var inventoried []setup.AgentParty
			ops := agentConnectionBatchOperations{
				find: func(r applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
					if !settled && len(r.Members) == 1 && r.Members[0].Application == "oa-claude-integration" {
						return staged, nil
					}
					return applications.AgentUpdateResult{Outcome: applications.OutcomeUnknown}, nil
				},
				commit: func(string) (applications.AgentUpdateResult, error) { return staged, nil },
				inventory: func(_ context.Context, p ...setup.AgentParty) error {
					inventoried = append(inventoried, p...)
					return nil
				},
				ready:    func(applications.AgentUpdateResult) error { return nil },
				complete: func(applications.AgentUpdateResult) error { return nil },
				settle: func(_ context.Context, r applications.AgentUpdateResult) error {
					if r.Intent != staged.Intent {
						t.Fatalf("settled %q", r.Intent)
					}
					if held {
						return windows.ERROR_SHARING_VIOLATION
					}
					settled = true
					return nil
				},
			}
			readOthers := func(pass string) {
				t.Helper()
				for _, party := range []setup.AgentParty{setup.AgentParty("opencode")} {
					if !slices.Contains(inventoried, party) && !slices.Contains(inventoried, "") {
						t.Errorf("%s: %s was not read; parties read %v", pass, party, inventoried)
					}
				}
			}
			err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, ops)
			var pending *agentConnectionUpdatePending
			if !errors.As(err, &pending) {
				t.Fatalf("held pass: %v, want the update to wait", err)
			}
			readOthers("held pass")
			held = false
			for pass := 1; pass <= 2; pass++ {
				inventoried = nil
				if err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, ops); err != nil {
					t.Fatalf("pass %d: %v; parties read %v", pass, err, inventoried)
				}
				readOthers("free pass")
			}
			if !settled {
				t.Fatal("the staged update was not settled")
			}
		})
	}
}
