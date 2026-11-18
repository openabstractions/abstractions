package oasetup

import (
	"context"
	"errors"

	"fmt"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"

	"time"
)

type StartHooks struct {
	Guard    func() error
	Activate func(context.Context) error
	Ready    func(context.Context) (bool, error)
	// exited receives the started runtime's exit, when activation started a
	// process it can watch. Nil when there is none.
	Exited <-chan error
	// Supervised reports whether a supervisor holds this account's
	// supervisor claim. Nil on systems whose service manager runs the
	// runtime directly.
	Supervised func() bool
}

// StartFailed begins every readiness failure of start.
const StartFailed = "OpenAbstractions could not start"

// readyProbeKey carries the start's readiness check to a launch that waits
// on something else, such as the desktop shell.
type readyProbeKey struct{}

func WithReadyProbe(ctx context.Context, ready func(context.Context) (bool, error)) context.Context {
	return context.WithValue(ctx, readyProbeKey{}, ready)
}

func readyProbe(ctx context.Context) func(context.Context) (bool, error) {
	ready, _ := ctx.Value(readyProbeKey{}).(func(context.Context) (bool, error))
	return ready
}

// startReadyPace is how long a start lets pass between two readiness checks.
const startReadyPace = 100 * time.Millisecond

func StartInstalled(ctx context.Context, h StartHooks) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.Guard(); err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	ready, err := h.Ready(probe)
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if ready {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := h.Activate(ctx); err != nil {
		return err
	}
	exited := h.Exited
	waitingOnClaim := false
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%s: the runtime was not ready within the start limit: %w", StartFailed, err)
		}
		ready, err := h.Ready(ctx)
		if ctx.Err() != nil {
			return fmt.Errorf("%s: the runtime was not ready within the start limit: %w", StartFailed, ctx.Err())
		}
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		if waitingOnClaim && !supervised(h) {
			if ready, err := h.Ready(ctx); err == nil && ready {
				return nil
			}
			return fmt.Errorf("%s: the runtime's supervisor exited before it was ready", StartFailed)
		}
		timer := time.NewTimer(startReadyPace)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%s: the runtime was not ready within the start limit: %w", StartFailed, ctx.Err())
		case cause := <-exited:
			timer.Stop()
			// A second supervisor exits when the runtime is already served:
			// one more probe tells that from a failed start.
			if ready, err := h.Ready(ctx); err == nil && ready {
				return nil
			}
			// A supervisor that finds another one holding the account's
			// claim exits with status 0, and this start waits for the claim
			// holder's runtime. A status 0 with no claim held is a stopped
			// supervisor and ends the start.
			if cause == nil && supervised(h) {
				exited, waitingOnClaim = nil, true
				continue
			}
			if cause == nil {
				cause = errors.New("exit status 0")
			}
			return fmt.Errorf("%s: the started runtime exited before it was ready: %w", StartFailed, cause)
		case <-timer.C:
		}
	}
}

func supervised(h StartHooks) bool { return h.Supervised != nil && h.Supervised() }

func StartReadyWith(ctx context.Context, client *resolution.Client) (bool, error) {
	for _, item := range runtimeContracts() {
		result, err := client.Resolve(ctx, wire.ResolveRequest{Capability: item[0], Contracts: []string{item[1]}, Scope: wire.ScopeLocal})
		if err != nil {
			var service *wire.ServiceError
			if errors.As(err, &service) {
				return false, err
			}
			return false, nil
		} // An unavailable transport is retried only inside the caller's budget.
		switch result.Status {
		case wire.ResolutionStatusResolved:
		case wire.ResolutionStatusNotReady, wire.ResolutionStatusUnavailable:
			return false, nil
		default:
			return false, fmt.Errorf("start readiness refused: %s: %s", item[0], result.Status)
		}
	}
	return true, nil
}
