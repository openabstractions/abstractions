package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/enginelaunch"
)

// providerLeaf is the runtime leaf one launch hands its provider (architect
// ruling 2026-11-28, engines off TCP, point H): an AF_UNIX listener in a
// private per-launch folder under the engine socket root, passed through
// the start's explicit handle list on Windows and as an inherited
// descriptor on Linux and macOS, and named in the provider's environment by
// identity.RuntimeLeafVariable. The runtime closes its copy once the start
// returns. A provider that serves its designated runtime channel serves it
// on the leaf alone, and every other provider ignores the leaf. The first
// Describe that answers, on the leaf or on the declared endpoint, records
// which one this launch serves (leafRace); from then on every runtime call
// to the declared endpoint dials the leaf (listen.Route), bound with
// BindInheritedUnixServer against the provider's job.
type providerLeaf struct {
	dir     *enginelaunch.SocketDir
	handoff *leafHandoff

	mu sync.Mutex
	// job answers whether a process belongs to the provider's tree; nil
	// until the start returned.
	job identity.TreeContains
	// served is leafUnknown until a Describe answered, then where.
	served  leafServed
	unroute func()
	closed  bool
}

type leafServed int

const (
	leafUnknown leafServed = iota
	leafOnLeaf
	leafOnEndpoint
)

// newProviderLeaf creates one launch's leaf under the engine socket root.
func newProviderLeaf() (*providerLeaf, error) {
	root, err := enginelaunch.SocketRoot()
	if err != nil {
		return nil, err
	}
	dir, err := enginelaunch.NewSocketDir(root)
	if err != nil {
		return nil, err
	}
	handoff, err := newLeafHandoff(dir)
	if err != nil {
		return nil, errors.Join(err, dir.Remove())
	}
	return &providerLeaf{dir: dir, handoff: handoff}, nil
}

// started records the provider's job and closes the runtime's copy of the
// listener; call it as soon as the start returns, whether or not it
// succeeded. A nil job leaves the leaf undialable.
func (l *providerLeaf) started(job identity.TreeContains) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.job = job
	l.mu.Unlock()
	return l.handoff.handed()
}

// dial connects to the leaf and binds its server to the provider's job
// before a byte is sent.
func (l *providerLeaf) dial(ctx context.Context) (net.Conn, error) {
	l.mu.Lock()
	job, closed := l.job, l.closed
	l.mu.Unlock()
	if closed || job == nil {
		return nil, fmt.Errorf("%w: the provider's runtime leaf is closed", enginelaunch.ErrEndpoint)
	}
	return enginelaunch.DialEndpoint(ctx, l.dir.Socket, job)
}

// where reports what the launch's provider serves its runtime channel on.
func (l *providerLeaf) where() leafServed {
	if l == nil {
		return leafOnEndpoint
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.served
}

// decide records where the provider answered first. On the leaf, every call
// this runtime makes to endpoint expecting program's server, or no server,
// dials the leaf from now on.
func (l *providerLeaf) decide(endpoint, program string, served leafServed) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.served != leafUnknown {
		return
	}
	l.served = served
	if served == leafOnLeaf && endpoint != "" {
		l.unroute = listen.Route(endpoint, program, l.dial)
	}
}

// close ends the leaf once the provider exited: its route, the runtime's
// copy if still open, and the launch folder. It is idempotent.
func (l *providerLeaf) close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	unroute := l.unroute
	l.mu.Unlock()
	if unroute != nil {
		unroute()
	}
	return errors.Join(l.handoff.close(), l.dir.Remove())
}

// leafRace is a probe's transport while a launch's leaf is undecided: each
// exchange goes to the declared endpoint and to the leaf at once, the first
// answer decides where the provider serves, and the other is cancelled. A
// probe exchanges only Describe, which has no effect, so the provider never
// acts twice. Once decided, the exchange goes where it answered.
type leafRace struct {
	ctx      context.Context
	leaf     *providerLeaf
	endpoint string
	// program is the provider's declared program, the server a routed
	// call expects.
	program string
	named   listen.FrameClient
	budget  time.Duration
}

func (r *leafRace) ExchangeFrame(frame []byte) ([]byte, error) {
	return r.ExchangeFrameTimed(frame, nil)
}

func (r *leafRace) ExchangeFrameTimed(frame []byte, timed func(int64) ([]byte, error)) ([]byte, error) {
	switch r.leaf.where() {
	case leafOnLeaf, leafOnEndpoint:
		// A decided leaf is routed: the declared endpoint's client dials it.
		return r.named.WithContext(r.ctx).ExchangeFrameTimed(frame, timed)
	}
	type answer struct {
		reply  []byte
		err    error
		served leafServed
	}
	ctx, cancel := context.WithCancel(r.ctx)
	defer cancel()
	answers := make(chan answer, 2)
	leafClient := listen.FrameClient{Endpoint: r.leaf.dir.Socket, Timeout: r.budget, MaxFrame: r.named.MaxFrame,
		Dialer: func(ctx context.Context, _ string) (net.Conn, error) { return r.leaf.dial(ctx) }}
	go func() {
		reply, err := r.named.WithContext(ctx).ExchangeFrameTimed(frame, timed)
		answers <- answer{reply, err, leafOnEndpoint}
	}()
	go func() {
		reply, err := leafClient.WithContext(ctx).ExchangeFrameTimed(frame, timed)
		answers <- answer{reply, err, leafOnLeaf}
	}()
	var first error
	for range 2 {
		a := <-answers
		if a.err == nil {
			r.leaf.decide(r.endpoint, r.program, a.served)
			return a.reply, nil
		}
		// The declared endpoint's refusal is the one a probe reports: a
		// provider that serves on its leaf answers there or not at all.
		if a.served == leafOnEndpoint || first == nil {
			first = a.err
		}
	}
	return nil, first
}
