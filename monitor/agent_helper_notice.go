package main

import (
	"context"
	"errors"
	"time"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The background presenter delegates the batch question and answer authority
// to Applications. It supplies the same positive connection inventory as Panel.
type agentHelperNotices struct{ batch func(context.Context) error }

type agentConnectionUpdatePending struct {
	Intent          string
	RestartRequired bool
	Err             error
}

func (e *agentConnectionUpdatePending) Error() string {
	return "update_pending: Close the assistant connections to finish: " + e.Err.Error()
}
func (e *agentConnectionUpdatePending) Unwrap() error { return e.Err }

type agentHelperParty struct {
	party setup.AgentParty
	name  string
}

// agentHelperServed reports whether an installer placed the helper image
// named base in an integrations folder; tests replace it.
var agentHelperServed = product.AgentHelperServed

// agentHelperParties lists the connections the helper update batch serves:
// each integration whose helper image an installer placed in an
// integrations folder, in integration catalogue order. No member's update
// depends on another's.
func agentHelperParties() []agentHelperParty {
	var parties []agentHelperParty
	for _, p := range knownAgentHelperParties() {
		if agentHelperServed(integrations.HelperOf(string(p.party))) {
			parties = append(parties, p)
		}
	}
	return parties
}

// knownAgentHelperParties lists every integration of the catalogue with a
// helper, whether its image is installed now or not. A recorded update is
// read against this list: its copies and its Undo stay while a package is
// missing.
func knownAgentHelperParties() []agentHelperParty {
	var parties []agentHelperParty
	for _, e := range integrations.All() {
		if integrations.HelperOf(e.Name) != "" {
			parties = append(parties, agentHelperParty{setup.AgentParty(e.Name), product.AgentConnectionTitle(e.Name)})
		}
	}
	return parties
}

func (n agentHelperNotices) raise(ctx context.Context) error { return n.batch(ctx) }

func defaultAgentHelperNotices() agentHelperNotices {
	return agentHelperNotices{batch: runAgentConnectionUpdateBatch}
}

// agentRestartRetryPause is the retry cadence while an approved update waits
// for running apps or for a file one of them holds, so the update finishes
// soon after the app closes.
const agentRestartRetryPause = 10 * time.Second

// errAgentConnectionWaits ends a pass in which some updates wait. The
// retry runs the pass again; those updates finish then.
var errAgentConnectionWaits = errors.New("some connection updates wait for a file in use")

// agentWaitsForApps reports a pending update that waits for a running app:
// for its restart or for a file it holds in use.
func agentWaitsForApps(pending *agentConnectionUpdatePending) bool {
	return pending.RestartRequired || errors.Is(pending.Err, errAgentConnectionWaits)
}

func agentHelperRetryPause(err error, pause time.Duration) time.Duration {
	var pending *agentConnectionUpdatePending
	if errors.As(err, &pending) && agentWaitsForApps(pending) && agentRestartRetryPause < pause {
		return agentRestartRetryPause
	}
	return pause
}

// agentWaitPauseLimit bounds the pause between passes while an update waits
// for something that does not clear by itself.
const agentWaitPauseLimit = time.Hour

// agentHelperNextPause returns the pause before the next pass and the wait
// pause after it. A wait for running apps keeps agentRestartRetryPause. Any
// other wait, such as a pin that cannot move now,
// pauses twice as long after each pass that still waits, up to
// agentWaitPauseLimit; any other answer starts the wait pause over.
func agentHelperNextPause(err error, pause, waitPause time.Duration) (next, nextWait time.Duration) {
	var pending *agentConnectionUpdatePending
	if errors.As(err, &pending) && !agentWaitsForApps(pending) {
		return waitPause, min(2*waitPause, agentWaitPauseLimit)
	}
	return agentHelperRetryPause(err, pause), pause
}

func raiseAgentHelperUpdatesAtLogin(ctx context.Context, n agentHelperNotices, pause time.Duration) error {
	var err error
	waitPause := pause
	for attempt := 0; attempt < 4; {
		if err = n.raise(ctx); err == nil {
			return nil
		}
		var pending *agentConnectionUpdatePending
		if !errors.As(err, &pending) {
			attempt++
		}
		if attempt == 4 {
			break
		}
		var next time.Duration
		next, waitPause = agentHelperNextPause(err, pause, waitPause)
		timer := time.NewTimer(next)

		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return err
}
