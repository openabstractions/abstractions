//go:build windows

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// A wait that does not clear by itself pauses longer after each pass, up to
// the limit; a restart wait and a wait for a file in use keep the restart
// cadence.
func TestAWaitingUpdatePausesLongerEachPass(t *testing.T) {
	wait := &agentConnectionUpdatePending{Intent: "intent", Err: errors.New("pin pending")}
	pause, waitPause := 30*time.Second, 30*time.Second
	var pauses []time.Duration
	for range 10 {
		var next time.Duration
		next, waitPause = agentHelperNextPause(wait, pause, waitPause)
		pauses = append(pauses, next)
	}
	for i := 1; i < len(pauses); i++ {
		if pauses[i] < pauses[i-1] || pauses[i] > agentWaitPauseLimit {
			t.Fatalf("pauses %v", pauses)
		}
	}
	if pauses[len(pauses)-1] != agentWaitPauseLimit {
		t.Fatalf("pauses %v never reach the limit", pauses)
	}
	restart := &agentConnectionUpdatePending{Intent: "intent", RestartRequired: true, Err: errors.New("restart")}
	if next, again := agentHelperNextPause(restart, pause, waitPause); next != agentRestartRetryPause || again != pause {
		t.Fatalf("restart pause %v, wait pause %v", next, again)
	}
	inUse := &agentConnectionUpdatePending{Intent: "intent", Err: errAgentConnectionWaits}
	if next, again := agentHelperNextPause(inUse, pause, waitPause); next != agentRestartRetryPause || again != pause {
		t.Fatalf("file in use pause %v, wait pause %v", next, again)
	}
}

// An update whose commit after publication answers update_pending waits.
func TestUpdatePendingAfterPublishIsAWait(t *testing.T) {
	calls := 0
	commit := func(string) (applications.AgentUpdateResult, error) {
		calls++
		if calls == 1 {
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Reason: "update_ready"}, nil
		}
		return applications.AgentUpdateResult{Outcome: applications.OutcomeUnavailable, Reason: "update_pending"}, nil
	}
	err := finishAgentConnectionUpdateBatchWithResult(context.Background(), "intent", commit, func() error { return nil }, nil, nil)
	var w *agentConnectionUpdateWait
	if !errors.As(err, &w) || w.intent != "intent" {
		t.Fatalf("after publish: %v", err)
	}
}
