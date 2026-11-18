package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	wire "github.com/openabstractions/abstraction-facade/go-core/go/abstraction/facade"
	applications "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/listen"
)

const panelOwnedApplication = "openabstractions-panel"

type panelOwnedPresenceCalls struct {
	announce func(context.Context, string, wire.ApplicationPresence) (wire.ApplicationChange, error)
	hold     func(context.Context, wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error)
	withdraw func(context.Context, string, string) error
}

func resolvePanelOwnedPresence(ctx context.Context) (panelOwnedPresenceCalls, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return panelOwnedPresenceCalls{}, err
	}
	return panelOwnedPresenceCalls{
		announce: func(ctx context.Context, key string, presence wire.ApplicationPresence) (wire.ApplicationChange, error) {
			return applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Announce(key, presence)
		},
		hold: func(ctx context.Context, presence wire.ApplicationPresence) (time.Time, wire.ApplicationChange, error) {
			return facade.HoldPresence(ctx, binding, presence)
		},
		withdraw: func(ctx context.Context, application, instance string) error {
			change, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).Withdraw(application, instance)
			if err != nil {
				return err
			}
			if change.Outcome != wire.ApplicationOutcomeApplied && change.Outcome != wire.ApplicationOutcomeStale {
				return fmt.Errorf("Panel withdrawal: %s", change.Reason)
			}
			return nil
		},
	}, nil
}

type panelOwnedPresence struct {
	calls    panelOwnedPresenceCalls
	instance string
	once     sync.Once
	// leaseEnd is the end of the lease the last applied announcement holds.
	// A renewal runs until then; after it the runtime has let the instance
	// lapse.
	leaseEnd atomic.Int64 // Unix nanoseconds
}

func (p *panelOwnedPresence) lease() time.Time { return time.Unix(0, p.leaseEnd.Load()) }

const panelOwnedLease = 30 * time.Second
const panelOwnedRenewal = 10 * time.Second

// The native directory assigns the handle. A lost first reply is returned as
// uncertainty; this owner never substitutes another handle or constructs a Core.
func announcePanelOwned(ctx context.Context, calls panelOwnedPresenceCalls) (*panelOwnedPresence, error) {
	submitted := time.Now()
	presence := wire.ApplicationPresence{Application: panelOwnedApplication, LeaseMs: panelOwnedLease.Milliseconds(),
		Interfaces: []wire.ApplicationInterface{},
		Contexts:   []wire.ApplicationContext{}}
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		return nil, err
	}
	change, err := calls.announce(ctx, key, presence)
	if err != nil {
		return nil, err
	}
	if change.Outcome != wire.ApplicationOutcomeApplied || change.Instance == "" {
		return nil, errors.New("Panel native announcement unavailable: " + change.Reason)
	}
	p := &panelOwnedPresence{calls: calls, instance: change.Instance}
	p.leaseEnd.Store(submitted.Add(panelOwnedLease).UnixNano())
	return p, nil
}

func (p *panelOwnedPresence) heartbeat(ctx context.Context, readmit func(context.Context) bool, retire func()) {
	for p.calls.hold != nil && ctx.Err() == nil {
		lastApplied, change, err := p.calls.hold(ctx, p.renewal())
		if !lastApplied.IsZero() {
			p.leaseEnd.Store(lastApplied.Add(panelOwnedLease).UnixNano())
		}
		if ctx.Err() != nil {
			return
		}
		var service *applications.ServiceError
		older := errors.As(err, &service) && service.Code == applications.ServiceErrorCodeUnknownMethod
		atLimit := err == nil && change.Outcome == wire.ApplicationOutcomeUnavailable && change.Reason == "hold_limit" && change.Instance == ""
		if older || atLimit {
			break
		}
		stale := err == nil && change.Outcome == wire.ApplicationOutcomeStale && change.Instance == ""
		if (stale || panelOwnedHoldClosed(err)) && readmit(ctx) {
			continue
		}
		if ctx.Err() == nil {
			retire()
		}
		return
	}
	// Fall back at the original lease cadence, even if opening the dedicated
	// session or receiving the fallback answer already took some time.
	next := func() time.Duration { return max(0, time.Until(p.lease().Add(panelOwnedRenewal-panelOwnedLease))) }
	timer := time.NewTimer(next())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			// The renewal may run until the lease it renews ends.
			callCtx, cancel := context.WithDeadline(ctx, p.lease())
			current := p.renew(callCtx, p.calls)
			cancel()
			if !current {
				retire()
				return
			}
			timer.Reset(next())
		}
	}
}

// Only a disconnect can retry a Hold transport failure. A joined proof,
// protocol or deadline failure remains terminal even if Close also failed.
func panelOwnedHoldClosed(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		for _, cause := range causes {
			if !panelOwnedHoldClosed(cause) {
				return false
			}
		}
		return len(causes) != 0
	}
	if cause := errors.Unwrap(err); cause != nil {
		return panelOwnedHoldClosed(cause)
	}
	return errors.Is(err, io.EOF) || listen.CallerClosed(err)
}

func (p *panelOwnedPresence) readmit(ctx context.Context, resolve func(context.Context) (panelOwnedPresenceCalls, error)) bool {
	calls, err := resolve(ctx)
	if err != nil || ctx.Err() != nil || calls.hold == nil || !p.renew(ctx, calls) {
		return false
	}
	// Only the original instance can keep this Core. Retirement lets its
	// existing owner start a new process if the runtime needs a new instance.
	p.calls = calls
	return true
}

func (p *panelOwnedPresence) renew(ctx context.Context, calls panelOwnedPresenceCalls) bool {
	key, err := applications.NewIdempotencyKey()
	if err != nil {
		return false
	}
	submitted := time.Now()
	change, err := calls.announce(ctx, key, p.renewal())
	if err != nil || change.Outcome != wire.ApplicationOutcomeApplied || change.Instance != p.instance {
		return false
	}
	p.leaseEnd.Store(submitted.Add(panelOwnedLease).UnixNano())
	return true
}

func (p *panelOwnedPresence) renewal() wire.ApplicationPresence {
	return wire.ApplicationPresence{Application: panelOwnedApplication, Instance: p.instance, LeaseMs: panelOwnedLease.Milliseconds(),
		Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{}}
}

func (p *panelOwnedPresence) withdraw() {
	p.once.Do(func() {
		// The withdrawal ends the lease it releases; after that lease the
		// runtime has let the instance lapse.
		ctx, cancel := context.WithDeadline(context.Background(), p.lease())
		defer cancel()
		// Expiry retains absence semantics if the runtime is unavailable.
		if err := p.calls.withdraw(ctx, panelOwnedApplication, p.instance); err != nil {
			slog.Info("Panel native presence withdrawal is unavailable", "component", "panel")
		}
	})
}
