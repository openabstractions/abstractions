package main

import (
	"context"
	"os"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A rights state with no epoch is known at the first read: the opening
// reads it once, reports the cause once and the start goes on.
func TestARightsStateWithoutAnEpochIsTriedOnce(t *testing.T) {
	options, _ := isolatedRuntime(t)
	a, policy, reported := unopenedAsks(t, options)
	var reads atomic.Int32
	replaceEpoch(t, func(context.Context, *rights.DecisionPolicy) (string, error) {
		reads.Add(1)
		return "", nil
	})
	a.openAfterRights(t.Context(), policy, false)
	if reads.Load() != 1 || len(*reported) != 1 {
		t.Fatalf("the epoch was read %d times and %d causes reported", reads.Load(), len(*reported))
	}
}

// While the Book takes no question, an app's first use without a deadline
// reads unavailable at once; no question is said to wait.
func TestFirstUseReadsUnavailableWhileTheBookIsClosed(t *testing.T) {
	restore := listen.SetIOIdle(rights.DecisionReadBudget)
	t.Cleanup(restore)
	options, _ := isolatedRuntime(t)
	a, policy, _ := unopenedAsks(t, options)
	replaceEpoch(t, func(context.Context, *rights.DecisionPolicy) (string, error) {
		return "", os.ErrPermission
	})
	a.openAfterRights(t.Context(), policy, false)
	subject := rwire.Subject{Account: a.rights.owner, Program: appProgram("editor")}
	if before := a.rights.decide(t.Context(), subject, "abstraction.model/lookup", "hf"); before.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatal("the fixture's first use is not refused for want of a grant", before)
	}
	decision, question := a.rights.decideAskingForQuestion(t.Context(), subject, nil, "abstraction.model/lookup", "hf")
	if decision.Outcome != rwire.DecisionOutcomeUnavailable || question != "" {
		t.Fatalf("a first use under a closed Book reads %v with question %q", decision.Outcome, question)
	}
}
