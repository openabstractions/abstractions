package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestApplicationPresenceHoldParkedWaitDoesNotRenew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		start := func(ctx context.Context, exited <-chan struct{}) <-chan bool {
			done := make(chan bool, 1)
			go func() {
				done <- waitForApplicationPresenceHold(ctx, watch.MaxWait, nil, exited, nil)
			}()
			return done
		}
		wantPending := func(done <-chan bool, name string) {
			t.Helper()
			select {
			case renewed := <-done:
				t.Fatalf("%s ended early with renewal %v", name, renewed)
			default:
			}
		}
		wantEnd := func(done <-chan bool, name string, wantRenew bool) {
			t.Helper()
			select {
			case renewed := <-done:
				if renewed != wantRenew {
					t.Fatalf("%s renewal %v, want %v", name, renewed, wantRenew)
				}
			default:
				t.Fatalf("%s remained waiting", name)
			}
		}

		plain := start(ctx, nil)
		exited := make(chan struct{})
		const afterLegacyEnd = time.Second
		parked := start(watch.WithParkedWait(ctx, time.Time{}), exited)
		budgeted := start(watch.WithParkedWait(ctx, time.Now().Add(watch.MaxWait+2*afterLegacyEnd)), nil)
		synctest.Wait()
		time.Sleep(watch.MaxWait + afterLegacyEnd)
		synctest.Wait()
		wantEnd(plain, "plain Hold", true)
		wantPending(parked, "undated parked Hold")
		wantPending(budgeted, "budgeted parked Hold")

		time.Sleep(afterLegacyEnd)
		synctest.Wait()
		wantEnd(budgeted, "parked Hold at its wire budget", false)
		wantPending(parked, "undated parked Hold")
		close(exited)
		synctest.Wait()
		wantEnd(parked, "parked Hold on process exit", false)
	})
}
