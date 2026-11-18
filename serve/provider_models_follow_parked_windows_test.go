//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/models"
)

// parkCountingModels is a models@1 fixture provider that counts the follow's
// Observe calls, parked and timed apart. A parked Observe answers changed
// once its change comes; a timed one answers unchanged at once.
type parkCountingModels struct {
	mu      sync.Mutex
	version int
	parked  int
	timed   int
	lists   int
	changed chan struct{}
	seen    chan struct{}
}

func (m *parkCountingModels) note() {
	select {
	case m.seen <- struct{}{}:
	default:
	}
}

func (m *parkCountingModels) bump() {
	m.mu.Lock()
	m.version++
	close(m.changed)
	m.changed = make(chan struct{})
	m.mu.Unlock()
}

type parkCountingCall struct {
	m      *parkCountingModels
	ctx    context.Context
	parked bool
}

func (c parkCountingCall) List(string, int64) (models.ModelList, error) {
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	c.m.lists++
	return models.ModelList{Outcome: models.ModelListOutcomeListed, Models: []models.ServedModel{{Modality: "image", Model: fmt.Sprintf("m%d", c.m.version)}},
		Version: fmt.Sprint(c.m.version)}, nil
}

func (c parkCountingCall) Observe(version string, _ int64) (models.ModelListObservation, error) {
	c.m.mu.Lock()
	if c.parked {
		c.m.parked++
	} else {
		c.m.timed++
	}
	current, changed := fmt.Sprint(c.m.version), c.m.changed
	c.m.mu.Unlock()
	c.m.note()
	if current != version {
		return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeChanged, Version: current}, nil
	}
	if !c.parked {
		return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeUnchanged, Version: version}, nil
	}
	select {
	case <-changed:
	case <-c.ctx.Done():
		return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeUnchanged, Version: version}, nil
	}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	return models.ModelListObservation{Outcome: models.ModelListObservationOutcomeChanged, Version: fmt.Sprint(c.m.version)}, nil
}

// serveParkCountingModels serves m on endpoint; offersPark sets hello bit 1.
func serveParkCountingModels(t *testing.T, endpoint string, m *parkCountingModels, offersPark bool, maxAge time.Duration) {
	t.Helper()
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	options := listen.SessionOptions{MaxSessions: 4, Capabilities: listen.CapabilityTimeout, MaxAge: maxAge}
	if offersPark {
		l = listen.SessionsWithParkedWait(l, options)
	} else {
		l = listen.Sessions(l, options)
	}
	ctx, cancel := context.WithCancel(t.Context())
	var calls sync.WaitGroup
	t.Cleanup(func() { cancel(); _ = l.Close(); calls.Wait() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			calls.Add(1)
			go func() {
				defer calls.Done()
				defer conn.Close()
				call, err := listen.ReceiveFramed(ctx, conn, listen.Program, 1<<20)
				if call != nil {
					defer call.Close()
				}
				if err != nil {
					return
				}
				d := &models.ModelsDispatcher{HandlerFor: func(ctx context.Context) models.Models { return parkCountingCall{m: m, ctx: ctx} }}
				if offersPark {
					d.ParkedObserve = func(ctx context.Context, timeoutMs *int64) (models.Models, error) {
						if _, err := call.AdmitParkedWait(ctx, timeoutMs, 0); err != nil {
							return nil, err
						}
						return parkCountingCall{m: m, ctx: ctx, parked: true}, nil
					}
				}
				reply, err := d.ExchangeFrameContext(listen.DispatchContext(ctx, call), call.Frame)
				if err == nil {
					_ = call.Reply(reply)
				}
			}()
		}
	}()
}

// The follow parks its Observe on a kept session whose hello offers parked
// waits: the provider counts one Observe per change and no timed one. A
// provider whose hello does not offer them gets timed calls.
func TestModelFollowParksOnAKeptSession(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	for _, offersPark := range []bool{true, false} {
		t.Run(fmt.Sprint("park=", offersPark), func(t *testing.T) {
			endpoint := listen.Endpoint(fmt.Sprintf("models-follow-park-%d-%v", os.Getpid(), offersPark))
			if err := listen.CanEver(endpoint, listen.Program); err != nil {
				t.Skipf("this platform's endpoint cannot carry Program proof: %v", err)
			}
			m := &parkCountingModels{changed: make(chan struct{}), seen: make(chan struct{}, 1)}
			serveParkCountingModels(t, endpoint, m, offersPark, 0)
			readings := &liveReadings{path: t.TempDir() + `\` + liveReadingsFile, report: func(err error) { t.Log(err) }}
			p := &runtimeProviders{principal: principal, liveReadings: readings, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
			s := &providerSupervisor{p: p, endpoint: endpoint, stop: make(chan struct{}), followWake: make(chan struct{}, 1)}
			s.file.Declaration.Name, s.file.Declaration.Program = "park-count", self
			following, stopFollowing := context.WithCancel(t.Context())
			followed := make(chan struct{})
			go func() { defer close(followed); s.followModels(following) }()
			t.Cleanup(func() { stopFollowing(); <-followed })
			counts := func() (int, int) {
				m.mu.Lock()
				defer m.mu.Unlock()
				return m.parked, m.timed
			}
			waitFor := func(done func(parked, timed int) bool) {
				t.Helper()
				for {
					if done(counts()) {
						return
					}
					select {
					case <-m.seen:
					case <-t.Context().Done():
						parked, timed := counts()
						t.Fatalf("parked %d, timed %d", parked, timed)
					}
				}
			}
			if !offersPark {
				waitFor(func(parked, timed int) bool { return timed >= 3 })
				if parked, _ := counts(); parked != 0 {
					t.Fatalf("parked %d on a session that offers no parked wait", parked)
				}
				return
			}
			// The first Observe sees version "" change to "0"; the follow
			// reads the list and parks on "0".
			waitFor(func(parked, _ int) bool { return parked == 2 })
			for change := 1; change <= 3; change++ {
				m.bump()
				waitFor(func(parked, _ int) bool { return parked == 2+change })
			}
			if parked, timed := counts(); parked != 5 || timed != 0 {
				t.Fatalf("parked %d, timed %d; want one parked Observe per change", parked, timed)
			}
		})
	}
}

// The follow rides across its kept session's age limit: a session the
// provider retires is reopened, and a change after the limit is still read.
func TestModelFollowOutlivesItsSessionsAge(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("models-follow-age-%d", os.Getpid()))
	if err := listen.CanEver(endpoint, listen.Program); err != nil {
		t.Skipf("this platform's endpoint cannot carry Program proof: %v", err)
	}
	// The provider's sessions serve new requests for maxAge after their
	// binding; the test lets that age pass between changes.
	const maxAge = 500 * time.Millisecond
	m := &parkCountingModels{changed: make(chan struct{}), seen: make(chan struct{}, 1)}
	serveParkCountingModels(t, endpoint, m, true, maxAge)
	readings := &liveReadings{path: t.TempDir() + `\` + liveReadingsFile, report: func(err error) { t.Log(err) }}
	p := &runtimeProviders{principal: principal, liveReadings: readings, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
	s := &providerSupervisor{p: p, endpoint: endpoint, stop: make(chan struct{}), followWake: make(chan struct{}, 1)}
	s.file.Declaration.Name, s.file.Declaration.Program = "age-count", self
	following, stopFollowing := context.WithCancel(t.Context())
	followed := make(chan struct{})
	go func() { defer close(followed); s.followModels(following) }()
	t.Cleanup(func() { stopFollowing(); <-followed })
	listed := func(want int) {
		t.Helper()
		for {
			m.mu.Lock()
			lists := m.lists
			m.mu.Unlock()
			if lists >= want {
				return
			}
			select {
			case <-m.seen:
			case <-followed:
				t.Fatalf("the follow ended after %d lists, want %d", lists, want)
			case <-t.Context().Done():
				t.Fatalf("%d lists, want %d", lists, want)
			}
		}
	}
	listed(1)
	for change := 2; change <= 3; change++ {
		select {
		case <-time.After(maxAge):
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		m.bump()
		listed(change)
		if open := s.followOpen.Load(); open != 1 {
			t.Fatalf("after change %d the follow holds %d sessions, want 1", change, open)
		}
	}
}
