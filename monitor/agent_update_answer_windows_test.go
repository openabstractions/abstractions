package main

import (
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// Ruling 49.7: while the person has not answered the update's question, the
// background batch follows that question through the asks operator's
// Observe on the real runtime. It commits once before the answer, once on
// it, and once after publishing.
func TestAgentUpdateFollowsItsQuestionToTheAnswer(t *testing.T) {
	book, id := observedRuntime(t, "agent-update-answer")
	var commits, published atomic.Int32
	commit := func(intent string) (applications.AgentUpdateResult, error) {
		commits.Add(1)
		if intent != "service-intent" {
			t.Error(intent)
		}
		record, found, err := book.ApplicationRecord(id)
		if err != nil || !found {
			t.Error(found, err)
		}
		reason := "update_ready"
		switch {
		case record.Pending():
			reason = "permission_pending"
		case published.Load() != 0:
			reason = "updated"
		}
		return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: reason, Intent: intent, Question: id}, nil
	}
	done := make(chan error, 1)
	go func() {
		done <- finishAgentConnectionUpdateBatch(t.Context(), "service-intent", commit, func() error { published.Add(1); return nil }, awaitPanelQuestionAnswer)
	}()
	awaitObservation(t, book)
	if n := commits.Load(); n != 1 {
		t.Fatalf("the batch committed %d times while the question was pending", n)
	}
	if _, outcome, err := book.AnswerApplication(id, "keep"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	if err := <-done; err != nil || commits.Load() != 3 || published.Load() != 1 {
		t.Fatal(commits.Load(), published.Load(), err)
	}
}
