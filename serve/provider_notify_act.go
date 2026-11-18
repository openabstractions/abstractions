package main

import (
	"context"
	"maps"
	"slices"
	"sync"
	"sync/atomic"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// notifyActs gathers the watcher runs that notifications ask for while an
// edit is under way, the declaration watchers aside. Each of those watchers
// then runs once, when the edit ends, in place of once per notification.
type notifyActs struct {
	mu     sync.Mutex
	open   int
	due    map[int]bool
	reason string
	// running is the pairing read share of the first open act.
	running any
}

// runningContext is a context for a read that names no caller: it carries
// the pairing read share of the first open act, if any.
func (a *notifyActs) runningContext() context.Context {
	a.mu.Lock()
	share := a.running
	a.mu.Unlock()
	ctx := watcherContext()
	if share == nil {
		return ctx
	}
	return context.WithValue(ctx, pairingReadShareKey{}, share)
}

// hold records the watchers due for a notification while an edit is under
// way, and reports whether it did.
func (a *notifyActs) hold(reason string, due []int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.open == 0 {
		return false
	}
	if a.due == nil {
		a.due = map[int]bool{}
	}
	for _, i := range due {
		a.due[i] = true
	}
	if a.reason == "" && len(due) > 0 {
		a.reason = reason
	}
	return true
}

// notifyAct is one edit's part of notifyActs.
type notifyAct struct {
	p     *runtimeProviders
	share any
	// running records that share is notifyActs.running.
	running bool
	// renewHosts records that the edit asks for a router host refresh.
	renewHosts bool
}

// beginEditAct begins the act of one provider edit, inside its host
// authority edit. The edit reads the pairing state once, and the watchers its
// notifications ask for, the declaration watchers aside, run once after the
// host authority edit finished (endEdit).
func (p *runtimeProviders) beginEditAct(ctx context.Context) (context.Context, *notifyAct) {
	ctx = sharePairingReads(ctx)
	return ctx, p.beginNotifyAct(ctx)
}

// editActEnded, when set, sees the end of each provider edit's act.
var editActEnded atomic.Pointer[func()]

// endEdit finishes the host authority edit, then ends the act: the held
// watchers run in their order. An edit that asks for a router host refresh
// and has no refresh watcher due refreshes first. A failed refresh marks an
// applied change "hosts:unavailable". Until the refresh ends, a host view
// recovery pass and awaitSettled wait (holdSettling): the refresh publishes
// the view.
func (a *notifyAct) endEdit(finish func(), change *wire.DeclarationChange) {
	p := a.p
	settled := p.hostBindings.holdSettling()
	defer settled()
	finish()
	p.acts.mu.Lock()
	p.acts.open--
	due, reason := p.acts.due, p.acts.reason
	p.acts.due, p.acts.reason = nil, ""
	p.acts.mu.Unlock()
	p.mu.Lock()
	watchers := slices.Clone(p.watchers)
	p.mu.Unlock()
	ctx := watcherContext()
	if a.share != nil {
		ctx = context.WithValue(ctx, pairingReadShareKey{}, a.share)
	}
	if a.running {
		defer func() {
			p.acts.mu.Lock()
			p.acts.running = nil
			p.acts.mu.Unlock()
		}()
	}
	refreshed, err := false, error(nil)
	order := slices.Sorted(maps.Keys(due))
	if !slices.ContainsFunc(order, func(i int) bool { return watchers[i].refreshHosts != nil }) {
		if a.renewHosts && p.remotesChanged != nil {
			refreshed, err = true, p.remotesChanged()
			if err != nil {
				p.report(err)
			}
		}
		settled()
	}
	for _, i := range order {
		ran, runErr := p.runWatchers(ctx, watchers, []int{i}, reason)
		if ran {
			refreshed, err = true, runErr
			settled()
		}
	}
	if a.renewHosts && refreshed && err != nil && change.Outcome == wire.DeclarationEditOutcomeApplied {
		change.Reason = "hosts:unavailable"
	}
	if seen := editActEnded.Load(); seen != nil {
		(*seen)()
	}
}

// beginNotifyAct holds the watcher runs of notifications, the declaration
// watchers aside, until the act ends. The pairing read share of ctx
// (sharePairingReads) goes to those runs. While the act is the first open
// one, reads that name no caller (Candidates) use the share too.
func (p *runtimeProviders) beginNotifyAct(ctx context.Context) *notifyAct {
	a := &notifyAct{p: p, share: ctx.Value(pairingReadShareKey{})}
	p.acts.mu.Lock()
	p.acts.open++
	if p.acts.running == nil && a.share != nil {
		p.acts.running, a.running = a.share, true
	}
	p.acts.mu.Unlock()
	return a
}
