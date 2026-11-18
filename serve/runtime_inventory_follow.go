package main

import (
	"context"
	"errors"
	"sync"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func (s *providerSupervisor) inventoryObserveNative() bool {
	description, ok := s.registrationDescription(s.file.bindingID())
	if !ok || description.Outcome != registration.DescriptionOutcomeDescribed {
		return false
	}
	for _, service := range description.Services {
		if service.Service == storageInventorySource && service.Readiness == wire.ServiceReadinessReady {
			return service.Capabilities["observe"] == string(watch.Native)
		}
	}
	return false
}

func (r attachedInventoryReader) observeInventory(ctx context.Context, cursor string, waitMs int64) (content.SourcePage, error) {
	budget := r.supervisor.p.timing.inventoryBudget
	if waitMs == 0 {
		budget = r.supervisor.p.timing.probeBudget
	}
	return r.readContext(ctx, budget, func(client *content.InventorySourceClient) (content.SourcePage, error) {
		return client.Observe(cursor, 1, waitMs)
	})
}

type inventoryObserveCall func(context.Context, string, int64) (content.SourcePage, error)

// attachedInventoryFollow owns the native invalidation of one composition.
// Closing changed retires both the path view and the Borrow observations
// published with its generation while preserving the previous advisory list.
type attachedInventoryFollow struct {
	ctx     context.Context
	cancel  context.CancelFunc
	changed chan struct{}
	once    sync.Once
	workers sync.WaitGroup
	// Written before changed closes and read by the producer after that close.
	lost *providerSupervisor
}

func newAttachedInventoryFollow(ctx context.Context) *attachedInventoryFollow {
	ctx, cancel := context.WithCancel(ctx)
	return &attachedInventoryFollow{ctx: ctx, cancel: cancel, changed: make(chan struct{})}
}

func (f *attachedInventoryFollow) close() {
	f.invalidate(nil)
	f.workers.Wait()
}

func (f *attachedInventoryFollow) invalidate(lost *providerSupervisor) {
	f.once.Do(func() {
		f.lost = lost
		close(f.changed)
		f.cancel()
	})
}

func (f *attachedInventoryFollow) start(observation *inventoryObservation, lost map[*providerSupervisor]inventoryGeneration) {
	generation := observation.generation
	for s, previous := range lost {
		if !previous.current() {
			delete(lost, s)
		}
	}
	if len(observation.native) == 0 {
		return
	}
	if generation.readiness == nil || generation.registry == nil || generation.rights == nil {
		observation.retry = true
		return
	}
	f.workers.Go(func() { f.watchAuthority(generation) })
	type anchor struct {
		reader attachedInventoryReader
		cursor string
	}
	var anchors []anchor
	for _, reader := range observation.native {
		if !generation.current() {
			return
		}
		s := reader.supervisor
		if _, suppressed := lost[s]; suppressed {
			observation.retry = true
			continue
		}
		// Take the cursor before Snapshot. A write between the two will
		// still invalidate this composition on the first parked exchange.
		page, err := reader.observeInventory(f.ctx, "", 0)
		if !generation.current() || f.ctx.Err() != nil {
			return
		}
		if err != nil || !inventoryObservePage(page) || !page.Complete || len(page.Changes) != 0 {
			lost[s] = generation
			observation.retry = true
			continue
		}
		anchors = append(anchors, anchor{reader: reader, cursor: page.Cursor})
	}
	if len(anchors) == 0 {
		return
	}
	observation.generation.native = f.changed
	followGeneration := observation.generation
	for _, anchor := range anchors {
		f.workers.Go(func() {
			f.followAttached(followGeneration, anchor.reader, anchor.cursor)
		})
	}
}

func (f *attachedInventoryFollow) watchAuthority(generation inventoryGeneration) {
	select {
	case <-f.ctx.Done():
		return
	case <-generation.readiness:
	case <-generation.registry:
	case <-generation.rights:
	}
	// The producer still waits for the checked Rights notification. The
	// invalidated authorization need not keep its IPC exchange parked.
	f.cancel()
}

// followAttached holds one verified session for this follow generation. Only
// the generated Observe and that session's hello can select WAIT-PUSH.
func (f *attachedInventoryFollow) followAttached(generation inventoryGeneration, reader attachedInventoryReader, cursor string) {
	var session *listen.FrameSession
	var readiness *attachedInventoryReadiness
	s := reader.supervisor
	failed := false
	defer func() {
		if session != nil {
			_ = session.Close()
		}
		if readiness != nil {
			readiness.close()
			s.removeAttachedReadiness(readiness, failed)
			close(readiness.closed)
		}
	}()
	legacy := false
	failed = f.follow(generation, s, cursor, func(ctx context.Context, cursor string, waitMs int64) (content.SourcePage, error) {
		if legacy {
			return reader.observeInventory(ctx, cursor, waitMs)
		}
		page, err := reader.readHeld(ctx, func() (content.SourcePage, error) {
			if session == nil {
				var err error
				session, err = s.localFrameClient(s.p.timing.inventoryBudget).OpenSession(ctx)
				if err != nil {
					// No Observe was sent. An older endpoint may still
					// accept a separately authenticated ordinary exchange.
					legacy = ctx.Err() == nil && !errors.Is(err, listen.ErrServerUntrusted) &&
						!errors.Is(err, listen.ErrCallerProofUnmet) && !errors.Is(err, listen.ErrProofRefusalProtocol) &&
						!errors.Is(err, listen.ErrSessionProtocol) && !errors.Is(err, context.DeadlineExceeded)
					return content.SourcePage{}, err
				}
				readiness = s.followAttachedReadiness(ctx, generation, session, func() { f.invalidate(nil) })
			}
			return inventorySessionClient(ctx, session).Observe(cursor, 1, waitMs)
		})
		if legacy {
			return reader.observeInventory(ctx, cursor, waitMs)
		}
		return page, err
	})
}

func inventorySessionClient(ctx context.Context, session *listen.FrameSession) *content.InventorySourceClient {
	return content.NewInventorySourceClient(inventorySessionTransport{ctx: ctx, session: session})
}

type inventorySessionTransport struct {
	ctx     context.Context
	session *listen.FrameSession
}

func (t inventorySessionTransport) ExchangeFrame(frame []byte) ([]byte, error) {
	return t.session.ExchangeFrameContext(t.ctx, frame)
}

// ExchangeFrameTimed carries the caller's remaining time to a server that
// reads timeout_ms.
func (t inventorySessionTransport) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	return t.session.ExchangeFrameTimedContext(t.ctx, frame, timed)
}

func (t inventorySessionTransport) ExchangeFrameParked(frame []byte, timed func(int64) ([]byte, error), parked func(*int64) ([]byte, error)) ([]byte, bool, error) {
	return t.session.ExchangeFrameParkedContext(t.ctx, frame, timed, parked)
}

// follow reports loss of the source separately from normal recomposition.
func (f *attachedInventoryFollow) follow(generation inventoryGeneration, supervisor *providerSupervisor, cursor string, read inventoryObserveCall) bool {
	const waitMs = int64(watch.MaxWait / time.Millisecond)
	for f.ctx.Err() == nil && generation.current() {
		start := time.Now()
		page, err := read(f.ctx, cursor, waitMs)
		if f.ctx.Err() != nil || !generation.current() {
			return false
		}
		if err != nil || !inventoryObservePage(page) || len(page.Changes) > 0 && page.Cursor == cursor {
			f.invalidate(supervisor)
			return true
		}
		if len(page.Changes) > 0 {
			f.invalidate(nil)
			return false
		}
		if !page.Complete || page.Cursor != cursor || time.Since(start) < watch.MaxWait {
			// An immediate unchanged answer would turn a parked exchange
			// into a poll. Let the existing compatibility path take over.
			f.invalidate(supervisor)
			return true
		}
	}
	return false
}

func inventoryObservePage(page content.SourcePage) bool {
	return page.Outcome == content.SourcePageOutcomePage && page.Cursor != "" && len(page.Cursor) <= 256 &&
		len(page.Changes) <= 1 && len(page.Stores) == 0 && len(page.Manifests) == 0 &&
		len(page.Objects) == 0 && len(page.Dangling) == 0 && page.Continuation == ""
}
