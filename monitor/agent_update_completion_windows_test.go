package main

import (
	"context"
	"errors"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

func completionFixture() (applications.AgentUpdateResult, askclient.RecordMetadata) {
	phase := applications.AgentUpdatePhaseReady
	readyAt := time.Now().UnixMilli()
	return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "updated", Intent: "retained-intent", Question: "native-question", Phase: &phase, ReadyUnixMs: &readyAt, Enrollments: []applications.AgentEnrollment{{Application: "oa-claude-integration", State: applications.AgentEnrollmentStateEnrolled}, {Application: "oa-opencode-integration", State: applications.AgentEnrollmentStateEnrolled}}}, askclient.RecordMetadata{ID: "native-question", Key: asks.AgentUpdateKey, Answered: time.Now().UTC().Format(time.RFC3339Nano)}
}

func TestAgentUpdateCompletionWaitsForFinalOwnerReadback(t *testing.T) {
	for _, mode := range []string{"pending", "not-now", "ready-failed", "readback-failed", "success"} {
		t.Run(mode, func(t *testing.T) {
			updated, _ := completionFixture()
			calls, notifications := 0, 0
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			commit := func(string) (applications.AgentUpdateResult, error) {
				calls++
				if mode == "pending" {
					cancel()
					return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "permission_pending"}, nil
				}
				if mode == "not-now" {
					return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "not_now"}, nil
				}
				if calls == 1 {
					return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
				}
				if mode == "readback-failed" && calls == 3 {
					return applications.AgentUpdateResult{}, errors.New("readback lost")
				}
				if calls == 2 {
					committed := updated
					phase := applications.AgentUpdatePhaseCommitted
					committed.Phase = &phase
					committed.ReadyUnixMs = nil
					return committed, nil
				}
				return updated, nil
			}
			err := finishAgentConnectionUpdateBatch(ctx, updated.Intent, commit, func() error { return nil }, nil, func(applications.AgentUpdateResult) error {
				if mode == "ready-failed" {
					return errors.New("cache remains stale")
				}
				return nil
			}, func(result applications.AgentUpdateResult) error {
				notifications++
				if result.Intent != updated.Intent {
					t.Fatal(result)
				}
				return nil
			})
			if mode == "success" {
				if err != nil || notifications != 1 || calls != 3 {
					t.Fatal(calls, notifications, err)
				}
			} else if notifications != 0 {
				t.Fatal("early success notification", mode, notifications)
			}
		})
	}
}

func TestAgentUpdateCompletionRecoveredOwnerFailureNotifiesOnlyAfterSuccess(t *testing.T) {
	result, _ := completionFixture()
	readyFailed := true
	proved := false
	notifications := 0
	commit := func(string) (applications.AgentUpdateResult, error) {
		if !proved {
			committed := result
			phase := applications.AgentUpdatePhaseCommitted
			committed.Phase = &phase
			committed.ReadyUnixMs = nil
			return committed, nil
		}
		return result, nil
	}
	ready := func(applications.AgentUpdateResult) error {
		if readyFailed {
			return errors.New("actual cache not current")
		}
		proved = true
		return nil
	}
	complete := func(applications.AgentUpdateResult) error { notifications++; return nil }
	if err := finishAgentConnectionUpdateBatch(context.Background(), result.Intent, commit, func() error { t.Fatal("completed image republished"); return nil }, nil, ready, complete); err == nil || notifications != 0 {
		t.Fatal(notifications, err)
	}
	readyFailed = false
	err := resumeAgentConnectionUpdates(func(applications.AgentUpdateRequest) (applications.AgentUpdateResult, error) {
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: result.Intent}, nil
	}, commit, ready, complete)
	if err != nil || notifications != 1 {
		t.Fatal(notifications, err)
	}
}

func TestAgentConnectionUndoReadyReplayPreservesPriorCompanionRecipe(t *testing.T) {
	result, _ := completionFixture()
	completed := 0
	err := finishAgentConnectionReady(result.Intent, result, func(string) (applications.AgentUpdateResult, error) {
		t.Fatal("Ready replay called Commit unnecessarily")
		return applications.AgentUpdateResult{}, nil
	}, func(applications.AgentUpdateResult) error {
		t.Fatal("Ready replay installed current recipe over retained version")
		return nil
	}, func(applications.AgentUpdateResult) error { completed++; return nil })
	if err != nil || completed != 1 {
		t.Fatal(err, completed)
	}
}
