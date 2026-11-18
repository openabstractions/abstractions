package main

import (
	"bytes"
	"context"
	"path/filepath"
	"slices"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// The inventory composition owns the session and both native waits. The
// supervisor borrows their events only for the same verified ready reading.
type attachedInventoryReadiness struct {
	processDone, processExited, imageChanged <-chan struct{}
	retired                                  <-chan struct{}
	closed                                   chan struct{}
	invalidate                               func()
	close                                    func()
}

func (s *providerSupervisor) canFollowAttachedReadiness() bool {
	contracts := s.file.Declaration.Contracts
	// Inventory changes do not cover the readiness of any other contract.
	return checksAttachedProviderImage(s.file) && len(contracts) == 1 && contracts[0] == storageInventorySource
}

func (s *providerSupervisor) followAttachedReadiness(ctx context.Context, generation inventoryGeneration, session *listen.FrameSession, invalidate func()) *attachedInventoryReadiness {
	if !s.canFollowAttachedReadiness() || !s.inventoryObserveNative() {
		return nil
	}
	pin, err := session.RetainParkedServerProcess()
	if err != nil {
		return nil
	}
	exits, err := watch.Exits(ctx, pin)
	_ = pin.Close()
	if err != nil {
		return nil
	}
	if exits.Mechanism() != watch.Native {
		_ = exits.Close()
		return nil
	}
	program := s.file.Declaration.Program
	images, err := watch.NewDirSource([]string{filepath.Dir(program)}, []string{program}, 0)
	if err != nil || images.Mechanism() != watch.Native {
		_ = exits.Close()
		if images != nil {
			_ = images.Close()
		}
		return nil
	}
	follow := &attachedInventoryReadiness{
		processDone: exits.Done(), processExited: exits.Exited(), imageChanged: images.Changes(),
		retired:    ctx.Done(),
		closed:     make(chan struct{}),
		invalidate: invalidate,
		close: func() {
			_ = images.Close()
			_ = exits.Close()
		},
	}
	if !s.confirmAttachedReadiness(ctx, generation, session, follow) {
		follow.close()
		return nil
	}
	return follow
}

func (s *providerSupervisor) confirmAttachedReadiness(ctx context.Context, generation inventoryGeneration, session *listen.FrameSession, follow *attachedInventoryReadiness) bool {
	probe, cancel := context.WithTimeout(ctx, s.p.timing.probeBudget)
	defer cancel()
	proof, why := s.openAttachedImage(probe)
	if why != "" {
		return false
	}
	defer proof.image.Close()
	var reading providerEndpointReading
	// Compare a complete Describe on the exact parked session with the
	// current supervisor reading. A new process at the same path does not
	// inherit the earlier process's readiness.
	readiness, _ := s.probeEndpointOn(probe, inventorySessionTransport{ctx: probe, session: session},
		func(ctx context.Context, services []wire.ServiceState, stores []string, observation *registration.Description) {
			reading = s.prepareEndpointReading(ctx, services, stores, observation)
		})
	if readiness != wire.DeclarationReadinessReady {
		return false
	}
	installed := false
	if s.checkHeldProviderImage(probe, proof, true, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !generation.current() || s.attachedReadiness != nil || s.missing || s.imageWhy != "" ||
			s.readiness != wire.DeclarationReadinessReady || !bytes.Equal(s.endpointDescription, reading.raw) ||
			!slices.Equal(s.accepted, reading.accepted) {
			return
		}
		select {
		case <-s.stop:
			return
		default:
		}
		s.attachedReadiness = follow
		s.signalAttachedReadinessLocked()
		installed = true
	}) != "" {
		return false
	}
	return installed
}

func (s *providerSupervisor) signalAttachedReadinessLocked() {
	if s.attachedWatchChanged != nil {
		close(s.attachedWatchChanged)
	}
	s.attachedWatchChanged = make(chan struct{})
}

func (s *providerSupervisor) removeAttachedReadiness(follow *attachedInventoryReadiness, failed bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.attachedReadiness != follow {
		return false
	}
	s.removeAttachedReadinessLocked(failed)
	return true
}

func (s *providerSupervisor) removeAttachedReadinessLocked(failed bool) {
	s.attachedReadiness = nil
	s.attachedWatchFailed = s.attachedWatchFailed || failed
	s.signalAttachedReadinessLocked()
}

func (s *providerSupervisor) attachedProcessEnded(follow *attachedInventoryReadiness) bool {
	s.mu.Lock()
	if s.attachedReadiness != follow {
		s.mu.Unlock()
		return false
	}
	s.removeAttachedReadinessLocked(false)
	exited := false
	select {
	case <-follow.processExited:
		s.setEndpointReadingLocked(providerEndpointReading{})
		s.readiness, s.why = wire.DeclarationReadinessUnreachable, "exited"
		exited = true
	default: // An ended native wait alone does not establish process exit.
	}
	s.mu.Unlock()
	follow.invalidate()
	<-follow.closed
	if exited {
		s.p.notify("provider inventory readiness exited")
	}
	return true
}

// A healthy attached source parks without the ready-probe timer. Only the
// existing fallback arms a timer, including when a native follow is absent
// or retired by Registry, Rights, or normal inventory recomposition.
func (s *providerSupervisor) waitAttachedReadiness(interval time.Duration) bool {
	for {
		s.mu.Lock()
		if s.attachedWatchChanged == nil {
			s.attachedWatchChanged = make(chan struct{})
		}
		follow, changed := s.attachedReadiness, s.attachedWatchChanged
		failed := s.attachedWatchFailed
		s.attachedWatchFailed = false
		s.mu.Unlock()
		select {
		case <-s.stop:
			return false
		default:
		}
		if failed {
			return true
		}
		if follow == nil {
			timer := time.NewTimer(interval)
			select {
			case <-s.stop:
				timer.Stop()
				return false
			case <-timer.C:
				return true
			case <-changed:
				timer.Stop()
				continue
			}
		}
		select {
		case <-s.stop:
			return false
		case <-changed:
			continue
		case <-follow.retired:
			// A normal generation retirement is not process loss. Join
			// its teardown before selecting an active or fallback mode.
			<-follow.closed
		case <-follow.processDone:
			select {
			case <-follow.retired:
				<-follow.closed
				continue
			default:
			}
			if s.attachedProcessEnded(follow) {
				return true
			}
		case _, open := <-follow.imageChanged:
			if !open && s.removeAttachedReadiness(follow, false) {
				follow.invalidate()
				<-follow.closed
			}
			// probe runs the same IMG-SUP checks and requests registry
			// review when it finds a changed image.
			return true
		}
	}
}

func (s *providerSupervisor) joinAttachedReadiness() {
	s.mu.Lock()
	follow := s.attachedReadiness
	s.mu.Unlock()
	if follow != nil {
		follow.invalidate()
		<-follow.closed
	}
}

// parksReadyChild reports a launched child that serves only the inventory
// source. Once ready it is read again on exit or a declaration change; a
// periodic Describe would cost the source a wakeup every probe.
func (s *providerSupervisor) parksReadyChild() bool {
	contracts := s.file.Declaration.Contracts
	return len(contracts) == 1 && contracts[0] == storageInventorySource
}
