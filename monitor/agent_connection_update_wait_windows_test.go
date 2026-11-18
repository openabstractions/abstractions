package main

import (
	"context"
	"errors"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// waitPass is a service with one retained update per intent name whose
// images are already published. Claude's update waits while held.
type waitPass struct {
	t                  *testing.T
	held               bool
	retainedOpenCode   bool
	inventoried        []setup.AgentParty
	published          map[string]int
	updated            map[string]bool
}

func waitImage(party setup.AgentParty) applications.AgentUpdateImage {
	name := "oa-" + string(party) + "-integration"
	return applications.AgentUpdateImage{Application: name, Program: name + ".stage", FileKey: name + "-key"}
}

var waitIntents = map[string]setup.AgentParty{"claude-intent": setup.AgentParty("claude"), "opencode-intent": setup.AgentParty("opencode"), "fresh-intent": setup.AgentParty("opencode")}

func (w *waitPass) ops() agentConnectionBatchOperations {
	view := func(intent string) applications.AgentUpdateResult {
		party := waitIntents[intent]
		result := applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: intent, Reason: "update_ready", StagedImages: []applications.AgentUpdateImage{waitImage(party)}}
		if w.published[waitImage(party).Application] > 0 {
			result.Reason = "updated"
		}
		return result
	}
	return agentConnectionBatchOperations{
		find: func(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
			if request.SourceProgram != "" || len(request.Members) != 1 {
				return applications.AgentUpdateResult{Outcome: applications.OutcomeUnknown}, nil
			}
			switch request.Members[0].Application {
			case "oa-claude-integration":
				if !w.updated["claude-intent"] {
					return view("claude-intent"), nil
				}
			case "oa-opencode-integration":
				if w.retainedOpenCode && !w.updated["opencode-intent"] {
					return view("opencode-intent"), nil
				}
			}
			return applications.AgentUpdateResult{Outcome: applications.OutcomeUnknown}, nil
		},
		commit: func(intent string) (applications.AgentUpdateResult, error) {
			if intent == "claude-intent" && w.held {
				return applications.AgentUpdateResult{Outcome: applications.OutcomeUnavailable, Reason: "update_pending"}, nil
			}
			result := view(intent)
			if result.Reason == "updated" {
				w.updated[intent] = true
			}
			return result, nil
		},
		inventory: func(_ context.Context, selected ...setup.AgentParty) error {
			w.inventoried = append(w.inventoried, selected...)
			return nil
		},
		ready:    func(applications.AgentUpdateResult) error { return nil },
		complete: func(applications.AgentUpdateResult) error { return nil },
	}
}

// A waiting update holds only its own members: while Claude's update waits
// on a held file, OpenCode's retained update finishes in the same pass, and
// the held one finishes exactly once in a later pass.
func TestAWaitingUpdateHoldsOnlyItsOwnMembers(t *testing.T) {
	w := &waitPass{t: t, held: true, retainedOpenCode: true, updated: map[string]bool{},
		published: map[string]int{"oa-claude-integration": 1, "oa-opencode-integration": 1}}
	err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, w.ops())
	var pending *agentConnectionUpdatePending
	if !errors.As(err, &pending) || errors.Is(err, setup.ErrAgentStopSave) {
		t.Fatalf("first pass: %v", err)
	}
	if !w.updated["opencode-intent"] || w.updated["claude-intent"] {
		t.Fatalf("first pass updated %v", w.updated)
	}
	w.held = false
	if err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, w.ops()); err != nil {
		t.Fatalf("pass after the release: %v", err)
	}
	if err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, w.ops()); err != nil {
		t.Fatalf("a pass with nothing left: %v", err)
	}
	if !w.updated["claude-intent"] {
		t.Fatalf("updated %v", w.updated)
	}
}
