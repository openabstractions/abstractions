package main

import (
	"context"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (r *applicationV3Receiver) Hold(application, instance string, waitMs int64) (wire.ApplicationChange, error) {
	if r.call == nil || r.host == nil || r.host.directory == nil || r.host.v3 == nil || r.call.SessionDone() == nil {
		return appChange(wire.ApplicationOutcomeForbidden, "caller"), nil
	}
	if waitMs < 0 || waitMs > watch.MaxWait.Milliseconds() {
		return appChange(wire.ApplicationOutcomeInvalid, "wait_ms"), nil
	}
	peer, peerErr := r.call.Peer()
	subject, session, err := presenceCaller(r.ctx, peer, peerErr, r.call.Recheck, r.host.owner)
	if err != nil {
		r.host.reportUnreadCaller("hold", err)
		if presenceCallerOutcome(err) == "unavailable" {
			return appChange(wire.ApplicationOutcomeUnavailable, "caller"), nil
		}
		return appChange(wire.ApplicationOutcomeForbidden, presenceCallerReason(err)), nil
	}
	subject = r.host.directory.presenceSubject(r.ctx, peer, subject, application)
	policy := r.host.v3.policy
	if policy == nil || policy.policy == nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "rights"), nil
	}
	ctx, cancel := context.WithCancel(rights.WithBoundPeer(r.ctx, peer))
	defer cancel()
	authorize := func() wire.ApplicationOutcome {
		// The call's first proof binds the subject. Revocation reads the
		// current announce decision without restarting the session age.
		switch policy.decide(ctx, subject, ActionApplicationAnnounce, "app:"+application).Outcome {
		case rwire.DecisionOutcomePermitted:
			return wire.ApplicationOutcomeApplied
		case rwire.DecisionOutcomeUnavailable:
			return wire.ApplicationOutcomeUnavailable
		default:
			return wire.ApplicationOutcomeForbidden
		}
	}
	if outcome := authorize(); outcome != wire.ApplicationOutcomeApplied {
		return appChange(outcome, "rights"), nil
	}
	pin, err := r.call.RetainProcess()
	if err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "process"), nil
	}
	defer pin.Close()
	process, err := pin.Captured().Process.AtLeast(identity.ProofKernel)
	if err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "process"), nil
	}
	exit, err := watch.Exits(ctx, pin)
	if err != nil {
		return appChange(wire.ApplicationOutcomeUnavailable, "process"), nil
	}
	defer exit.Close()
	if exit.Mechanism() != watch.Native {
		return appChange(wire.ApplicationOutcomeUnavailable, "process"), nil
	}
	d := r.host.directory
	finish := func(hold *applicationPresenceHold, outcome wire.ApplicationOutcome) wire.ApplicationChange {
		d.mu.Lock()
		defer d.unlock()
		if outcome == wire.ApplicationOutcomeApplied {
			select {
			case <-exit.Done():
				outcome = wire.ApplicationOutcomeStale
			default:
				if alive, err := pin.Alive(); err != nil || !alive || ctx.Err() != nil {
					outcome = wire.ApplicationOutcomeStale
				}
			}
		}
		return d.settlePresenceHoldLocked(hold, outcome)
	}
	// Subscribe before publishing custody. A committed edit either precedes
	// the admission decision or waits for the token it must recheck.
	var admission sync.Mutex
	var hold *applicationPresenceHold
	stopRights := policy.policy.OnChange(func() {
		admission.Lock()
		current := hold
		admission.Unlock()
		if current != nil && ctx.Err() == nil {
			if outcome := authorize(); outcome != wire.ApplicationOutcomeApplied {
				finish(current, outcome)
			}
		}
	})
	defer func() {
		cancel()
		stopRights()
	}()
	admit := func() wire.ApplicationChange {
		admission.Lock()
		defer admission.Unlock()
		if outcome := authorize(); outcome != wire.ApplicationOutcomeApplied {
			return appChange(outcome, "rights")
		}
		if !d.lock(ctx) {
			return appChange(wire.ApplicationOutcomeUnavailable, "caller")
		}
		defer d.unlock()
		if alive, err := pin.Alive(); err != nil || !alive || ctx.Err() != nil {
			return appChange(wire.ApplicationOutcomeStale, "")
		}
		var result wire.ApplicationChange
		hold, result = d.installPresenceHoldLocked(subject, session, application, instance, process)
		return result
	}
	if result := admit(); hold == nil {
		return result, nil
	}
	if waitForApplicationPresenceHold(ctx, time.Duration(waitMs)*time.Millisecond, hold.done, exit.Exited(), exit.Done()) {
		return finish(hold, authorize()), nil
	}
	return finish(hold, wire.ApplicationOutcomeStale), nil
}

// waitForApplicationPresenceHold reports an ordinary wait's renewal point.
// Rights and takeover publish the existing terminal result under directory
// custody. Losing the retained exit source ends the wait as well.
func waitForApplicationPresenceHold(ctx context.Context, wait time.Duration, settled, exited, exitDone <-chan struct{}) bool {
	_, parked := watch.ParkedWaitBudget(ctx, wait)
	waiting, stop := context.WithCancel(ctx)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		select {
		case <-settled:
		case <-exited:
		case <-exitDone:
		case <-waiting.Done():
		}
		stop()
	}()
	defer func() {
		stop()
		<-joined
	}()
	result, err := watch.NewGate(1).Wait(waiting, wait, watch.Probe{
		Read:    func() (bool, error) { return false, nil },
		Recheck: waiting.Err,
	})
	// An explicit parked budget ends the caller's wait and cannot renew.
	return err == nil && result == watch.Unchanged && !parked
}
