package main

import (
	"context"
	"errors"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// waitPass is a service with one retained update per intent name. Claude's
// update waits while held; OpenCode has a retained update or none.
type waitPass struct {
	t                  *testing.T
	held               bool
	retainedOpenCode   bool
	prepares           int
	prepared           []string
	published, closing map[string]int
	updated            map[string]bool
}

func waitImage(party setup.AgentParty) applications.AgentUpdateImage {
	name := "oa-" + string(party) + "-integration"
	return applications.AgentUpdateImage{Application: name, Program: name + ".stage", FileKey: name + "-key"}
}

var waitIntents = map[string]setup.AgentParty{"claude-intent": setup.AgentClaude, "opencode-intent": setup.AgentOpenCode, "fresh-intent": setup.AgentOpenCode}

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
		prepare: func(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
			w.prepares++
			for _, m := range request.Members {
				w.prepared = append(w.prepared, m.Application)
			}
			return view("fresh-intent"), nil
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
		inventory: func(_ context.Context, selected ...setup.AgentParty) ([]agentConnectionBatchMember, error) {
			var members []agentConnectionBatchMember
			for _, party := range []setup.AgentParty{setup.AgentClaude, setup.AgentOpenCode} {
				if agentConnectionPartySelected(party, selected) && w.published[waitImage(party).Application] == 0 {
					members = append(members, agentConnectionBatchMember{party: party, program: string(party)})
				}
			}
			return members, nil
		},
		stage: func(_ context.Context, m agentConnectionBatchMember) (*agentConnectionBatchStage, error) {
			image := waitImage(m.party)
			return &agentConnectionBatchStage{previous: setup.AgentEnrollmentCapture{Application: image.Application, Revision: "kept-revision"}, source: "installed-source", program: image.Program,
				confirm: func(program, key string) error {
					if program != image.Program || key != image.FileKey {
						return errors.New("stage identity differs")
					}
					return nil
				}, close: func() error { return nil }}, nil
		},
		publish: func(_ context.Context, stages []*agentConnectionBatchStage) error {
			for _, s := range stages {
				w.published[s.previous.Application]++
			}
			return nil
		},
		ready:    func(applications.AgentUpdateResult) error { return nil },
		complete: func(applications.AgentUpdateResult) error { return nil },
	}
}

// A waiting update holds only its own members: while Claude's update waits
// on a held file, OpenCode's retained or fresh update finishes in the same
// pass, and the held one finishes exactly once in a later pass.
func TestAWaitingUpdateHoldsOnlyItsOwnMembers(t *testing.T) {
	for _, retained := range []bool{true, false} {
		name := "fresh"
		if retained {
			name = "retained"
		}
		t.Run(name, func(t *testing.T) {
			w := &waitPass{t: t, held: true, retainedOpenCode: retained, published: map[string]int{}, updated: map[string]bool{}}
			err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, w.ops())
			var pending *agentConnectionUpdatePending
			if !errors.As(err, &pending) || errors.Is(err, setup.ErrAgentStopSave) {
				t.Fatalf("first pass: %v", err)
			}
			if w.published["oa-opencode-integration"] != 1 || w.published["oa-claude-integration"] != 0 {
				t.Fatalf("first pass published %v", w.published)
			}
			if retained && w.prepares != 0 || !retained && (w.prepares != 1 || len(w.prepared) != 1 || w.prepared[0] != "oa-opencode-integration") {
				t.Fatalf("prepares %d of %v", w.prepares, w.prepared)
			}
			w.held = false
			if err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, w.ops()); err != nil {
				t.Fatalf("pass after the release: %v", err)
			}
			if err := runAgentConnectionUpdateBatchOwned(context.Background(), "", nil, applications.AgentUpdateRequest{}, w.ops()); err != nil {
				t.Fatalf("a pass with nothing left: %v", err)
			}
			if w.published["oa-claude-integration"] != 1 || w.published["oa-opencode-integration"] != 1 || !w.updated["claude-intent"] {
				t.Fatalf("published %v updated %v", w.published, w.updated)
			}
		})
	}
}
