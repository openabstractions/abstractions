package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstraction-facade/go/client"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// chargedWaitCase prepares one observation on a runtime host (resolving and
// taking a first cursor) and returns the call that then waits.
type chargedWaitCase struct {
	name    string
	prepare func(ctx context.Context, options runtimeFlags) (wait func(context.Context) error, err error)
}

// waitsReach polls the process's gate counts until want holds.
func waitsReach(ctx context.Context, want func(held, charged int) bool) (int, int, bool) {
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		held, charged := watch.Waits()
		if want(held, charged) {
			return held, charged, true
		}
		select {
		case <-ctx.Done():
			return held, charged, false
		case <-tick.C:
		}
	}
}

// Every runtime host's observation, called through its endpoint and
// generated dispatch, waits as a charged wait and holds no gate slot.
func TestEveryHostsWaitIsCharged(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current platform")
	}
	options, _ := isolatedRuntime(t)
	ctx, cancel := context.WithTimeout(t.Context(), runtimeWait)
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("startup: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	defer func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	}()
	cases := []chargedWaitCase{
		{"config observer", func(ctx context.Context, options runtimeFlags) (func(context.Context) error, error) {
			observer, err := fixtureMachine(t, options.endpoint).ResolveConfigObserver(ctx, client.Requirements{})
			if err != nil {
				return nil, fmt.Errorf("resolve: %w", err)
			}
			first, err := observer.WithContext(ctx).Observe(wire.RunOverrides{}, "", 0)
			if err != nil {
				return nil, fmt.Errorf("snapshot: %w", err)
			}
			return func(ctx context.Context) error {
				_, err := observer.WithContext(ctx).Observe(wire.RunOverrides{}, first.Cursor, 30000)
				return err
			}, nil
		}},
	}
	// Each host gets an equal share of the time left, so one slow host
	// cannot hide the others.
	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(runtimeWait)
	}
	share := time.Until(deadline) / time.Duration(len(cases)+1)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			caseCtx, caseEnd := context.WithTimeout(t.Context(), share)
			defer caseEnd()
			wait, err := c.prepare(caseCtx, options)
			if err != nil {
				t.Fatal(err)
			}
			baseHeld, baseCharged, _ := waitsReach(caseCtx, func(int, int) bool { return true })
			callCtx, stop := context.WithCancel(caseCtx)
			ended := make(chan error, 1)
			go func() { ended <- wait(callCtx) }()
			held, charged, ok := waitsReach(callCtx, func(_, charged int) bool { return charged > baseCharged })
			stop()
			err = <-ended
			if !ok {
				t.Fatalf("no charged wait appeared: %d slots, %d charged (before: %d, %d); the call ended with %v", held, charged, baseHeld, baseCharged, err)
			}
		})
	}
}
