package main

import (
	"context"
	"errors"
	"fmt"
)

type applicationLoginState struct {
	enabled bool
	changed <-chan struct{}
}

type runtimeLogonApply func(context.Context, bool) error

// This first source slice establishes the service-owned reconciliation. The
// package, platform integration and demand-activation companions must qualify
// their real backends before any platform can report successful reconciliation.
var errRuntimeLogonPrerequisite = errors.New("runtime login integration prerequisites are not qualified")

func runtimeLogonUnavailable(platform string) error {
	return fmt.Errorf("%w: %s package and activation companion required", errRuntimeLogonPrerequisite, platform)
}

// watchRuntimeLogon serializes platform operations over fresh service snapshots.
// A change during an operation is observed immediately afterwards; a previous
// removal therefore cannot finish after a newer registration's platform write.
// The directory notifies on every presence heartbeat, so an operation runs
// only for the first snapshot and when enabled differs from the last attempt.
// A refused operation waits for the next change of enabled, or a runtime
// start, and each distinct (enabled, error) refusal is reported once.
// No registration, permission, accepted work or process is rolled back here.
func watchRuntimeLogon(parent context.Context, read func(context.Context) (applicationLoginState, error), apply runtimeLogonApply, report func(error)) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		type refusal struct {
			enabled bool
			err     string
		}
		var attempted bool
		haveAttempted := false
		reported := map[refusal]bool{}
		for {
			if ctx.Err() != nil {
				return
			}
			state, err := read(ctx)
			if err != nil {
				if ctx.Err() == nil && report != nil {
					report(fmt.Errorf("runtime login snapshot: %w", err))
				}
				return
			}
			if !haveAttempted || state.enabled != attempted {
				attempted, haveAttempted = state.enabled, true
				if err := apply(ctx, state.enabled); err != nil {
					// A partial failure leaves the platform between states; the
					// next change of enabled runs the opposite operation in full.
					key := refusal{state.enabled, err.Error()}
					if ctx.Err() == nil && report != nil && !reported[key] {
						reported[key] = true
						report(fmt.Errorf("runtime login reconciliation: %w", err))
					}
				} else {
					clear(reported)
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-state.changed:
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}
