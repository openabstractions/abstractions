package main

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
	"golang.org/x/sys/windows"
)

func TestAgentConnectionPublicationPendingPreservesOriginalError(t *testing.T) {
	original := errors.Join(setup.ErrAgentUpdateRestartRequired, fmt.Errorf("private image path: %w", windows.ERROR_SHARING_VIOLATION))
	commits, ready := 0, 0
	err := finishAgentConnectionUpdateBatch(context.Background(), "same-intent", func(intent string) (applications.AgentUpdateResult, error) {
		commits++
		if intent != "same-intent" {
			t.Fatal(intent)
		}
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
	}, func() error { return original }, nil, func(applications.AgentUpdateResult) error { ready++; return nil })
	var pending *agentConnectionUpdatePending
	if !errors.As(err, &pending) || pending.Err != original || !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || pending.Intent != "same-intent" || !pending.RestartRequired || commits != 1 || ready != 0 {
		t.Fatal("safe logging changed original pending error or native authority", err, commits, ready)
	}
}

func TestAgentConnectionBatchPublishesOnlyServiceReady(t *testing.T) {
	for _, reason := range []string{"not_now", "changed_old_image", "permission_pending", "update_ready"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, published := 0, 0
			commit := func(intent string) (applications.AgentUpdateResult, error) {
				if intent != "service-intent" {
					t.Fatal(intent)
				}
				calls++
				if reason == "permission_pending" {
					cancel()
				}
				if calls == 2 {
					return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "updated"}, nil
				}
				return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: reason}, nil
			}
			err := finishAgentConnectionUpdateBatch(ctx, "service-intent", commit, func() error { published++; return nil }, nil)
			if reason == "update_ready" {
				if err != nil || published != 1 || calls != 2 {
					t.Fatal(published, calls, err)
				}
			} else if published != 0 {
				t.Fatal("published before native Update", reason)
			}
		})
	}
}

// A member whose pin was refused reads as not enrolled ("disconnected"). The
// next batch leaves it out without an error, so the other helpers update.
func TestAgentConnectionBatchLeavesOutARefusedMember(t *testing.T) {
	asked := map[setup.AgentParty]bool{}
	err := ownedAgentConnectionUpdatesWith(context.Background(), &servicePanel{}, func(_ context.Context, party setup.AgentParty) (string, string) {
		asked[party] = true
		return "disconnected", ""
	})
	if err != nil {
		t.Fatalf("a refused member stopped the batch: %v", err)
	}
	if len(asked) != len(agentHelperParties()) {
		t.Fatalf("parties read %v", asked)
	}
}

func TestAgentConnectionButtonProjectsOwningBatchOutcome(t *testing.T) {
	for _, reason := range []string{"permission_pending", "not_now", "updated", "update_ready"} {
		t.Run(reason, func(t *testing.T) {
			published, completed := 0, 0
			var result agentHelperUpdateResult
			commit := func(string) (applications.AgentUpdateResult, error) {
				state := reason
				if published != 0 {
					state = "updated"
				}
				return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: state, Intent: "same-intent"}, nil
			}
			err := finishAgentConnectionUpdateBatchWithResult(context.Background(), "same-intent", commit, func() error { published++; return nil }, nil, func(value agentHelperUpdateResult) { result = value }, func(applications.AgentUpdateResult) error { return nil }, func(applications.AgentUpdateResult) error { completed++; return nil })
			want := reason
			if reason == "update_ready" {
				want = "updated"
			}
			if err != nil || result.Outcome != want {
				t.Fatal(result, err)
			}
			if reason == "permission_pending" || reason == "not_now" {
				if published != 0 || completed != 0 {
					t.Fatal("pending/declined update performed effects")
				}
			} else if completed != 1 {
				t.Fatal("completion omitted", completed)
			}
		})
	}
	var result agentHelperUpdateResult
	err := finishAgentConnectionUpdateBatchWithResult(context.Background(), "same-intent", func(string) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
	}, func() error { return setup.ErrAgentUpdateRestartRequired }, nil, func(value agentHelperUpdateResult) { result = value })
	if err != nil || result.Outcome != "update_pending" || !result.RestartRequired {
		t.Fatal(result, err)
	}
}

func TestAgentConnectionButtonObservesLoginPendingIntent(t *testing.T) {
	for _, reason := range []string{"permission_pending", "not_now"} {
		finds, commits := 0, 0
		result, retained, err := retainedAgentConnectionUpdateResult(setup.AgentParty("claude"), func(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
			finds++
			if len(request.Members) != 1 || request.Members[0].Application != "oa-claude-integration" || request.SourceProgram != "" {
				t.Fatal(request)
			}
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "login-intent"}, nil
		}, func(intent string) (applications.AgentUpdateResult, error) {
			commits++
			if intent != "login-intent" {
				t.Fatal(intent)
			}
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: intent, Question: "actual-question", Reason: reason}, nil
		})
		if err != nil || !retained || result.Outcome != reason || result.Reason != reason || result.Intent != "login-intent" || result.Question != "actual-question" || finds != 1 || commits != 1 {
			t.Fatal(result, retained, finds, commits, err)
		}
	}
}

func TestAgentConnectionCompletedIntentContinuesToSourceInventory(t *testing.T) {
	result, stopped, err := retainedAgentConnectionUpdateResult(setup.AgentParty("claude"), func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "completed-undo"}, nil
	}, func(string) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "completed-undo", Reason: "updated"}, nil
	})
	if err != nil || stopped || result.Outcome != "updated" {
		t.Fatal(result, stopped, err)
	}
}

func TestAgentConnectionReadyRetainedIntentNamesAllItsMembers(t *testing.T) {
	capture := applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "login-or-review-intent", Reason: "update_ready", StagedImages: []applications.AgentUpdateImage{
		{Application: "oa-claude-integration", Program: "claude-stage", FileKey: "claude-key"},
		{Application: "oa-opencode-integration", Program: "opencode-stage", FileKey: "opencode-key"},
	}}
	observed, stopped, err := retainedAgentConnectionUpdateResult(setup.AgentParty("claude"), func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) { return capture, nil }, func(string) (applications.AgentUpdateResult, error) { return capture, nil })
	if err != nil || stopped || observed.ready == nil {
		t.Fatal(observed, stopped, err)
	}
	parties, err := agentConnectionRetainedParties(*observed.ready)
	if err != nil || len(parties) != 2 || !agentConnectionPartySelected(setup.AgentParty("claude"), parties) || !agentConnectionPartySelected(setup.AgentParty("opencode"), parties) {
		t.Fatal(parties, err)
	}
}

func TestAgentConnectionBatchWaitsForCompanionReadyAndNativeReadback(t *testing.T) {
	var order []string
	commits := 0
	commit := func(intent string) (applications.AgentUpdateResult, error) {
		if intent != "intent" {
			t.Fatal(intent)
		}
		commits++
		if commits == 1 {
			order = append(order, "native-ready")
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
		}
		order = append(order, "native-updated")
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "updated"}, nil
	}
	err := finishAgentConnectionUpdateBatch(context.Background(), "intent", commit, func() error { order = append(order, "publish"); return nil }, nil, func(result applications.AgentUpdateResult) error {
		if result.Reason != "updated" {
			t.Fatal("companion ran before native enrollment")
		}
		order = append(order, "companion-ready")
		return nil
	})
	want := []string{"native-ready", "publish", "native-updated", "companion-ready", "native-updated"}
	if err != nil || !reflect.DeepEqual(order, want) {
		t.Fatal(order, err)
	}
}

func TestAgentConnectionRetainedApprovalRepairsFailedCompanionWithoutPublish(t *testing.T) {
	updated := applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "updated"}
	commit := func(intent string) (applications.AgentUpdateResult, error) {
		if intent != "same-intent" {
			t.Fatal(intent)
		}
		return updated, nil
	}
	readyCalls := 0
	ready := func(applications.AgentUpdateResult) error {
		readyCalls++
		if readyCalls == 1 {
			return errors.New("loaded cache remains stale")
		}
		return nil
	}
	err := finishAgentConnectionUpdateBatch(context.Background(), "same-intent", commit, func() error { t.Fatal("completed native image republished"); return nil }, nil, ready)
	if err == nil {
		t.Fatal("companion failure claimed success")
	}
	err = resumeAgentConnectionUpdates(func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "same-intent"}, nil
	}, commit, ready)
	if err != nil || readyCalls != 2 {
		t.Fatal("retained approval did not resume exact companion owner", readyCalls, err)
	}
}

func TestAgentConnectionBatchBusyRetainsSameIntent(t *testing.T) {
	err := finishAgentConnectionUpdateBatch(context.Background(), "same-intent", func(string) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
	}, func() error { return setup.ErrAgentUpdateRestartRequired }, nil)
	var pending *agentConnectionUpdatePending
	if !errors.As(err, &pending) || pending.Intent != "same-intent" || !pending.RestartRequired {
		t.Fatal(err)
	}
}

func TestAgentConnectionBatchChangedInputStopsWithoutRestartClaim(t *testing.T) {
	err := finishAgentConnectionUpdateBatch(context.Background(), "same-intent", func(string) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
	}, func() error { return errors.New("changed staged image") }, nil)
	var pending *agentConnectionUpdatePending
	if err == nil || errors.As(err, &pending) {
		t.Fatal(err)
	}
}

func TestAgentConnectionFreshRunRecoversPublishBeforeLostFinalCommit(t *testing.T) {
	published, enrolled := false, false
	lostFinal := true
	commits := 0
	commit := func(intent string) (applications.AgentUpdateResult, error) {
		if intent != "retained-service-intent" {
			t.Fatal(intent)
		}
		commits++
		if !published {
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
		}
		if lostFinal {
			return applications.AgentUpdateResult{}, errors.New("final Commit reply lost")
		}
		enrolled = true
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "updated"}, nil
	}
	err := finishAgentConnectionUpdateBatch(context.Background(), "retained-service-intent", commit, func() error { published = true; return nil }, nil)
	if err == nil || !published || enrolled {
		t.Fatal("missing reproduced published/uncommitted edge", published, enrolled, err)
	}
	lostFinal = false
	// New invocation has no staged object or old enrollment capture. Its
	// readonly service lookup discovers the retained batch by registered app.
	finds := 0
	err = resumeAgentConnectionUpdates(func(request applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
		finds++
		if len(request.Members) != 1 || request.Members[0].ExpectedRevision != "" || request.Members[0].StagedProgram != "" || request.SourceProgram != "" {
			t.Fatal(request)
		}
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "retained-service-intent"}, nil
	}, commit)
	if err != nil || !enrolled || commits != 5 || finds != len(agentHelperParties()) {
		t.Fatal("fresh invocation did not finish retained service proof", enrolled, commits, finds, err)
	}
}

func TestAgentConnectionRecoveryNeverClaimsUpdatedFromCurrentBytes(t *testing.T) {
	for _, reason := range []string{"changed_staged_image", "changed_registration"} {
		err := resumeAgentConnectionUpdates(func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "intent"}, nil
		}, func(string) (applications.AgentUpdateResult, error) {
			return applications.AgentUpdateResult{Outcome: applications.OutcomeConflict, Reason: reason}, nil
		})
		if err == nil {
			t.Fatal("current bytes bypassed final service proof", reason)
		}
	}
}

func TestAgentConnectionBatchRetriesLostFinalCommitWithoutRepublishing(t *testing.T) {
	commits, published := 0, 0
	err := finishAgentConnectionUpdateBatch(context.Background(), "same-intent", func(string) (applications.AgentUpdateResult, error) {
		commits++
		if commits == 1 {
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
		}
		if commits == 2 {
			return applications.AgentUpdateResult{}, errors.New("transport interrupted")
		}
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "updated"}, nil
	}, func() error { published++; return nil }, nil)
	if err != nil || published != 1 || commits != 3 {
		t.Fatal(published, commits, err)
	}
}

func TestAgentConnectionRecoveryRefusesFailedLookup(t *testing.T) {
	committed := false
	err := resumeAgentConnectionUpdates(func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeForbidden, Reason: "operator"}, nil
	}, func(string) (applications.AgentUpdateResult, error) {
		committed = true
		return applications.AgentUpdateResult{}, nil
	})
	if err == nil || committed {
		t.Fatal("failed lookup bypassed recovery authority", err, committed)
	}
}

