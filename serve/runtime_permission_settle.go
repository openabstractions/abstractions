package main

import (
	"context"
	watch "github.com/openabstractions/abstraction-watch/go"
	"log/slog"
	"sync"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askswire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// permissionSettler withdraws pending typed permission requests the person
// no longer needs to answer (asks ASK-A13): after every committed rights
// change (RIGHTS-R23), each pending occurrence's exact effect is decided
// again, and one a rule or default now permits, or a Block refuses, leaves
// the Book. It runs off the editing goroutine: an operator Allow commits its
// rights effect while the Book is pinned, and the settler takes the Book
// lock. Changes that arrive while a pass runs fold into one more pass.
//
// Its lifetime is the runtime's: followRights starts it, and the stop it
// returns removes the change subscription, cancels the pass in flight and
// waits for it, so no pass edits the Book once the asks host starts closing.
type permissionSettler struct {
	mu sync.Mutex
	// recheck is the one asynchronous recheck pass (watch.Recheck); nil
	// until followRights.
	recheck *watch.Recheck
	// decide is the decision a pass reads; tests replace it.
	decide func(context.Context, rwire.PermissionEffect) rwire.BatchDecision
	// done, when set, is called after each pass; tests wait on it.
	done func()
}

// followRights settles pending typed requests after every committed rights
// change, and once now for a change committed while the runtime was down
// (ASK-A13, RIGHTS-R23). The returned stop removes the subscription,
// cancels the pass in flight and waits for it; the runtime calls it before
// the asks host closes.
func (a *runtimeAsks) followRights(ctx context.Context) (stop func()) {
	if a == nil || a.rights == nil || a.rights.policy == nil {
		return func() {}
	}
	s := &a.settler
	s.mu.Lock()
	if s.decide == nil {
		s.decide = func(ctx context.Context, effect rwire.PermissionEffect) rwire.BatchDecision {
			return a.permissionDecision(ctx, effect, "")
		}
	}
	s.recheck = watch.NewRecheck(ctx, 0, a.withdrawSettledPermissions)
	s.recheck.After = func() {
		s.mu.Lock()
		done := s.done
		s.mu.Unlock()
		if done != nil {
			done()
		}
	}
	recheck := s.recheck
	s.mu.Unlock()
	a.releaseResponderAllows(time.Now())
	stopFlights := a.startAllowFlights(ctx)
	remove := a.rights.policy.OnChange(func() { a.book.Gate().Advance(); a.settleSoon() })
	// An answered Allow whose rule landed under the answer's own edit is
	// noted on the pass its answer requests (ASK-O18).
	a.book.OnAwaitingEnforcement(a.settleSoon)
	go a.followHostView(ctx)
	a.settleSoon()
	return func() {
		remove()
		// A pass holds the Book while it decides; cancel and join it before
		// taking the Book to clear the signal. A signal in between requests
		// nothing from the stopped recheck.
		recheck.Stop()
		stopFlights()
		a.book.OnAwaitingEnforcement(nil)
	}
}

// settleSoon starts a pass, or marks one more pass for the running one.
// Before followRights and after stop it starts nothing.
func (a *runtimeAsks) settleSoon() {
	s := &a.settler
	s.mu.Lock()
	recheck := s.recheck
	s.mu.Unlock()
	if recheck != nil {
		recheck.Request()
	}
}

// withdrawSettledPermissions decides every pending typed occurrence again and
// withdraws each whose decision is now permitted or denied. A decision that
// cannot be read, that still lacks a grant, or that the pass's context ended,
// keeps the request pending.
func (a *runtimeAsks) withdrawSettledPermissions(ctx context.Context) {
	a.completeRecordedAllows(ctx)
	a.noteEnforced(ctx)
	a.withdrawDecidedFirstUse(ctx)
	decide := a.settler.decide
	if decide == nil {
		return
	}
	pending, err := a.book.PendingTypedPermissions()
	if err != nil {
		a.report(err)
		return
	}
	for _, record := range pending {
		if ctx.Err() != nil {
			return
		}
		_, err := a.book.WithdrawSettledPermission(record.ID, func(p asks.TypedPermission) bool {
			decision := decide(ctx, p.Effect)
			if ctx.Err() != nil {
				return false
			}
			switch permissionDisposition(decision, len(p.Effect.Selections)) {
			case askswire.PermissionOutcomePermitted, askswire.PermissionOutcomeDenied:
				return true
			}
			return false
		})
		if err != nil {
			a.report(err)
		}
	}
}

// withdrawDecidedFirstUse withdraws each open first-use question whose every
// target the person's rules now decide, permitted or denied: a rule written since it was
// asked, such as the receiver name an installed integration answers, or a
// Block the person set elsewhere, leaves it nothing to ask.
func (a *runtimeAsks) withdrawDecidedFirstUse(ctx context.Context) {
	if a.rights == nil || a.rights.policy == nil {
		return
	}
	withdrawn, err := a.book.WithdrawPendingPermissions(a.rights.owner, func(p asks.PermissionRequest) bool {
		if len(p.Targets) == 0 || ctx.Err() != nil {
			return false
		}
		for _, t := range p.Targets {
			// The person's rules alone decide here; a standing default that
			// permits still leaves a receiver name to the person.
			switch a.rights.policy.DecideContext(ctx, rwire.Subject{Account: t.Account, Program: t.Program}, t.Action, t.Resource).Outcome {
			case rwire.DecisionOutcomePermitted, rwire.DecisionOutcomeDenied:
			default:
				return false
			}
		}
		return ctx.Err() == nil
	})
	if err != nil {
		a.report(err)
	}
	for _, record := range withdrawn {
		slog.Info("asks: first-use question withdrawn: Rights decides it now", "question_id", record.ID, "key", record.Key)
	}
}

// noteEnforced reports each answered Allow whose rule now stands to the Book's
// operator observations (ASK-O18). Rights' durable completion receipts decide:
// a typed effect's or a first-use Allow's. A receipt that cannot be read
// leaves the Allow awaiting the next change.
func (a *runtimeAsks) noteEnforced(ctx context.Context) {
	for _, id := range a.book.AwaitingEnforcement() {
		if ctx.Err() != nil {
			return
		}
		applied, err := a.rights.policy.AppliedPermissionEffect(id)
		if err == nil && !applied {
			applied, err = a.rights.policy.AppliedFirstUseAllow(id)
		}
		if err != nil {
			a.report(err)
			continue
		}
		if applied {
			a.book.NoteEnforced(id)
		}
	}
}
