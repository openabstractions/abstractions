package main

import (
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func TestAttachedInventoryReadinessParksUntilNativeProcessExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop, exit, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
		invalidated := make(chan struct{})
		joined := make(chan struct{})
		s := &providerSupervisor{
			p:         &runtimeProviders{changes: make(chan struct{})},
			stop:      stop,
			readiness: wire.DeclarationReadinessReady,
			accepted:  []string{ResourceStore("fixture")},
			attachedReadiness: &attachedInventoryReadiness{
				processDone: finished, processExited: exit, closed: joined,
				invalidate: func() {
					close(invalidated)
					close(joined)
				},
			},
		}
		result := make(chan bool, 1)
		go func() { result <- s.waitAttachedReadiness(defaultProviderTiming.probeReady) }()
		synctest.Wait()
		idleSpan := 2 * defaultProviderTiming.probeReady
		time.Sleep(idleSpan)
		synctest.Wait()
		select {
		case <-result:
			t.Fatal("an idle verified provider requested another readiness probe")
		default:
		}

		close(exit)
		close(finished)
		synctest.Wait()
		select {
		case <-invalidated:
		default:
			t.Fatal("native process exit left the inventory follow active")
		}
		select {
		case next := <-result:
			if !next || s.ready() || len(s.acceptedInventoryStores()) != 0 {
				t.Fatal("native process exit did not withdraw readiness and request a replacement probe")
			}
		default:
			t.Fatal("native process exit did not wake the supervisor")
		}
		if !s.waitAttachedReadiness(defaultProviderTiming.probeReady) {
			t.Fatal("a provider without native coverage lost the compatible ready-probe timer")
		}
		close(stop)
		if s.waitAttachedReadiness(defaultProviderTiming.probeReady) {
			t.Fatal("a stopped supervisor requested another probe")
		}
	})
}
