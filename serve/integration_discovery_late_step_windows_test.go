//go:build windows

package main

import (
	"context"
	"sync"
	"testing"
	"time"

	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A discovery step that never returns holds up no connection check: the
// discovery worker takes the next request, and that pass makes the
// connection checks while the held step still runs.
func TestADiscoveryStepThatNeverReturnsHoldsUpNoCheck(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	shortStartCheck(t)
	release := make(chan struct{})
	var once sync.Once
	decide := run.d.decide
	run.d.decide = func(ctx context.Context, s rights.Subject, action, resource string) (bool, error) {
		held := false
		if action == ActionApplicationRegisterSelf {
			once.Do(func() { held = true })
		}
		if held {
			<-release
		}
		return decide(ctx, s, action, resource)
	}
	checks := make(chan struct{}, 16)
	run.d.afterDiscovery = func(context.Context) {
		select {
		case checks <- struct{}{}:
		default:
		}
	}
	t.Cleanup(func() {
		// The held step ends; the test's folders stay until its pass has.
		close(release)
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for run.d.discoveryHeld.Load() {
			<-tick.C
		}
	})
	run.d.followIntegrationDiscovery(run.ctx)
	run.d.integrationRecheck()
	ctx := run.ctx
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	select {
	case <-checks:
	case <-ctx.Done():
		t.Fatal("a held discovery step held up every connection check")
	}
}
