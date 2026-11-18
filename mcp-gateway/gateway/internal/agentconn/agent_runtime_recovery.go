package agentconn

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"sync"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/runtime/readyhint"
	identity "github.com/openabstractions/abstraction-identity"
)

// agentRuntimeChanges translates ready notifications into verified native
// runtime occurrences. Notifications do not allow tools to run. The same
// source and chat supervisors perform their ordinary admission on each wake.
type agentRuntimeChanges struct {
	mu      sync.Mutex
	process identity.Process
	current uint64
	changed chan struct{}
	done    chan struct{}
	// selectRuntime names the runtime whose readiness this watches: the
	// runtime the connection's calls go to.
	selectRuntime func(context.Context) (bootstrap.Selection, error)
}

// startAgentRuntimeChanges watches the readiness of the runtime selectRuntime
// names; nil selects the installed runtime.
func startAgentRuntimeChanges(ctx context.Context, selectRuntime func(context.Context) (bootstrap.Selection, error)) *agentRuntimeChanges {
	if selectRuntime == nil {
		selectRuntime = func(ctx context.Context) (bootstrap.Selection, error) { return agentRuntimeSelect(ctx) }
	}
	changes := &agentRuntimeChanges{changed: make(chan struct{}), done: make(chan struct{}), selectRuntime: selectRuntime}
	go changes.follow(ctx)
	return changes
}

func (s *agentRuntimeChanges) generation() uint64 {
	current, _ := s.snapshot()
	return current
}

func (s *agentRuntimeChanges) snapshot() (uint64, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current, s.changed
}

func (s *agentRuntimeChanges) waitNext(ctx context.Context, after uint64) (uint64, error) {
	for {
		current, changed := s.snapshot()
		if current > after {
			return current, nil
		}
		select {
		case <-changed:
		case <-s.done:
			return 0, errors.New("native runtime readiness observation ended")
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

// observe counts a verified runtime occurrence. With published set, a pulse
// from the runtime already seen counts too: the runtime publishes again when
// its registration enrollments change, and parked chats admit again.
func (s *agentRuntimeChanges) observe(process identity.Process, published bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !published && s.process.PID == process.PID && s.process.StartTime.Equal(process.StartTime) && s.process.Generation == process.Generation {
		return
	}
	s.process = process
	s.current++
	log.Printf("agent runtime: runtime ready pid=%d generation=%d", process.PID, s.current)
	close(s.changed)
	s.changed = make(chan struct{})
}

// agentRuntimeSelect and agentRuntimeActivate select and start the installed
// runtime; tests replace them.
var (
	agentRuntimeSelect   = bootstrap.SelectInstalled
	agentRuntimeActivate = bootstrap.ActivateInstalled
)

func (s *agentRuntimeChanges) follow(ctx context.Context) {
	defer close(s.done)
	selection, err := s.selectRuntime(ctx)
	if err != nil {
		log.Printf("agent runtime: readiness is not watched; the runtime is unselected: %v", err)
		return
	}
	endpoint := selection.Endpoint
	s.startAbsent(ctx, selection)
	woken := false
	for ctx.Err() == nil {
		changed, stop, err := readyhint.WatchRuntimeReady(ctx, endpoint)
		if err != nil {
			log.Printf("agent runtime: readiness is not watched: %v", err)
			return
		}
		// Reopen the event before reading the new runtime to cover another
		// update between notification delivery and native verification.
		if process, err := s.readOccurrence(ctx, endpoint); err == nil {
			s.observe(process, woken)
		} else if woken {
			log.Printf("agent runtime: readiness pulse unverified: %v", err)
		}
		var observed bool
		select {
		case _, observed = <-changed:
		case <-ctx.Done():
		}
		_ = stop()
		if !observed {
			return
		}
		woken = true
	}
}

// startAbsent starts the installed runtime once when its endpoint
// is absent, through the same activation default discovery uses: the
// selected installation's own start, within the start's default budget. A
// running runtime, a refused start or an upgrade in progress leaves the
// connection waiting for the runtime's readiness notification. An endpoint
// ABSTRACTION_RUNTIME_ENDPOINT names is another runtime's, so nothing starts
// for it.
func (s *agentRuntimeChanges) startAbsent(ctx context.Context, selection bootstrap.Selection) {
	if selection.EndpointFromEnvironment {
		return
	}
	if _, err := s.readOccurrence(ctx, selection.Endpoint); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	budget, cancel := context.WithTimeout(ctx, bootstrap.DefaultActivationBudget)
	defer cancel()
	_ = agentRuntimeActivate(budget, selection)
}

func (s *agentRuntimeChanges) readOccurrence(ctx context.Context, endpoint string) (identity.Process, error) {
	selection, err := s.selectRuntime(ctx)
	if err != nil {
		return identity.Process{}, err
	}
	if selection.Endpoint != endpoint {
		return identity.Process{}, errors.New("native runtime endpoint changed")
	}
	// This proof does not activate a runtime. The registered successor has
	// to reach its own readiness point and answer on the verified transport.
	transport, err := nativeMessagesTransport(ctx, client.NewVerified(endpoint, selection.Server))
	if err != nil {
		return identity.Process{}, err
	}
	session, err := transport.OpenSession(ctx)
	if err != nil {
		return identity.Process{}, err
	}
	defer session.Close()
	pin, err := session.RetainParkedServerProcess()
	if err != nil {
		return identity.Process{}, err
	}
	defer pin.Close()
	process, err := pin.Captured().Process.AtLeast(identity.ProofKernel)
	if err != nil {
		return identity.Process{}, err
	}
	if alive, err := pin.Alive(); err != nil || !alive || process.Recycled || process.PID <= 0 || process.Generation == 0 && process.StartTime.IsZero() {
		return identity.Process{}, errors.Join(errors.New("native runtime occurrence is unreadable"), err)
	}
	return process, nil
}
