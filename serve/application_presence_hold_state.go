package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

const applicationPresenceHoldLimit = 32

type applicationPresenceHold struct {
	instance string
	done     chan struct{}
	result   wire.ApplicationChange
}

func (l applicationLease) expiredAt(now time.Time) bool {
	return l.hold == nil && !now.Before(l.deadline)
}

// heldApplicationExpiries carries display values separately from the stored
// expiry used by cursors. Only held instances have a clock-derived value.
type heldApplicationExpiries map[string]int64

func (e heldApplicationExpiries) with(lease applicationLease, asOf time.Time) heldApplicationExpiries {
	if e == nil {
		e = make(heldApplicationExpiries)
	}
	e[lease.value.Instance] = asOf.Add(lease.leaseSpan).UnixMilli()
	return e
}

func (e heldApplicationExpiries) apply(instances []wire.ApplicationInstance) {
	if len(e) == 0 {
		return
	}
	for i := range instances {
		if expiry, held := e[instances[i].Instance]; held {
			instances[i].ExpiresUnixMs = expiry
		}
	}
}

// finish publishes a single result under the directory's writer lock. The
// receiver reads it after done closes.
func (hold *applicationPresenceHold) finish(outcome wire.ApplicationOutcome) {
	hold.result = appChange(outcome, "")
	if outcome == wire.ApplicationOutcomeApplied {
		hold.result.Instance = hold.instance
	}
	close(hold.done)
}

// installPresenceHoldLocked runs after authority and the exact native
// process pin are admitted. The map contains one owner per instance.
func (d *applicationDirectory) installPresenceHoldLocked(subject rights.Subject, session, application, instance string, process identity.Process) (*applicationPresenceHold, wire.ApplicationChange) {
	lease, current := d.instances[instance]
	if !current || lease.expiredAt(d.now()) {
		return nil, appChange(wire.ApplicationOutcomeStale, "")
	}
	if lease.application != application || lease.owner.Account != subject.Account || !oasetup.SamePrograms(lease.owner.Program, subject.Program) || lease.session != session {
		return nil, appChange(wire.ApplicationOutcomeForbidden, "")
	}
	if lease.announcer == nil || process.PID <= 0 || process.StartTime.IsZero() && process.Generation == 0 || lease.announcer.StartTime.IsZero() && lease.announcer.Generation == 0 {
		return nil, appChange(wire.ApplicationOutcomeUnavailable, "process")
	}
	if !sameInboxProcess(*lease.announcer, process) {
		return nil, appChange(wire.ApplicationOutcomeForbidden, "")
	}
	previous := lease.hold
	if previous == nil {
		held := 0
		for _, existing := range d.instances {
			if existing.hold != nil {
				held++
			}
		}
		if held >= applicationPresenceHoldLimit {
			return nil, appChange(wire.ApplicationOutcomeUnavailable, "hold_limit")
		}
	}
	hold := &applicationPresenceHold{instance: instance, done: make(chan struct{})}
	lease.hold = hold
	d.instances[instance] = lease
	d.wakePresenceDeadlineLocked()
	if previous != nil {
		previous.finish(wire.ApplicationOutcomeApplied)
	}
	return hold, wire.ApplicationChange{Outcome: wire.ApplicationOutcomeApplied, Instance: instance}
}

// settlePresenceHoldLocked acts only for the current owner. A timed answer
// starts the original lease length again. An ended call lapses the instance.
func (d *applicationDirectory) settlePresenceHoldLocked(hold *applicationPresenceHold, outcome wire.ApplicationOutcome) wire.ApplicationChange {
	lease, current := d.instances[hold.instance]
	if !current || lease.hold != hold {
		return hold.result
	}
	lease.hold = nil
	if outcome == wire.ApplicationOutcomeApplied {
		lease.heldRenewal = true
		lease.deadline = d.now().Add(lease.leaseSpan)
		lease.value.ExpiresUnixMs = lease.deadline.UnixMilli()
		d.instances[hold.instance] = lease
		d.wakePresenceDeadlineLocked()
	} else {
		d.instances[hold.instance] = lease
		d.recordPresenceEndLocked(lease, applicationPresenceLapsed)
		d.removeInstanceLocked(hold.instance)
		d.expireNativeInboxesLocked()
		d.recheckMessageReceiverLocked(lease.application)
	}
	d.notifyDirectoryLocked()
	hold.finish(outcome)
	return hold.result
}
