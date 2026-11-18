//go:build (darwin && cgo) || linux

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"sync"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
)

// ownedApplicationProcess is an owned launch's started process on macOS and
// Linux: the identity pin of the direct child, the held image it was started
// from and the binding it answers for. Each platform supplies runsImage, the
// check that the pinned process still runs that image, and matchRequest, the
// check that a request came from it.
type ownedApplicationProcess struct {
	mu      sync.Mutex
	pin     *identity.Binding
	image   oasetup.OwnedApplicationImage
	binding ownedApplicationBinding
}

// bindStarted fills the binding from the pin's bound process and checks it
// once.
func (p *ownedApplicationProcess) bindStarted(ctx context.Context) error {
	peer, err := p.pin.Peer()
	if err != nil {
		return err
	}
	process, err := peer.Process.AtLeast(identity.ProofBound)
	if err != nil {
		return err
	}
	p.binding.pid = process.PID
	p.binding.generation = process.Generation
	p.binding.started = time.Time{}
	return p.check(ctx, p.binding)
}

// guard is the session's lifetime check: the process, then the caller's
// authority.
func (p *ownedApplicationProcess) guard(authority func(context.Context, ownedApplicationBinding) error) func(context.Context, ownedApplicationBinding) error {
	return func(ctx context.Context, b ownedApplicationBinding) error {
		if err := p.check(ctx, b); err != nil {
			return err
		}
		return authority(ctx, b)
	}
}

// authenticate admits an announcement only from the pinned process, and
// answers with the pin's own peer.
func (p *ownedApplicationProcess) authenticate(ctx context.Context, requestPeer *identity.Peer, match ownedApplicationRequestMatcher) (*identity.Peer, error) {
	if requestPeer == nil || match == nil {
		return nil, identity.ErrNotProven
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pin == nil {
		return nil, identity.ErrPeerGone
	}
	if err := p.checkLocked(ctx, p.binding); err != nil {
		return nil, err
	}
	if err := p.matchRequest(match); err != nil {
		return nil, err
	}
	peer, err := p.pin.Peer()
	if err != nil {
		return nil, err
	}
	requestProcess, requestErr := requestPeer.Process.AtLeast(identity.ProofKernel)
	process, processErr := peer.Process.AtLeast(identity.ProofBound)
	if requestErr != nil || processErr != nil || requestProcess.PID != process.PID {
		return nil, identity.ErrPeerMoved
	}
	if err := p.checkLocked(ctx, p.binding); err != nil {
		return nil, err
	}
	return peer, nil
}

func newUnixOwnedApplicationSession(b ownedApplicationBinding, in io.WriteCloser, out io.ReadCloser, guard func(context.Context, ownedApplicationBinding) error, auth ownedApplicationAnnounceAuthenticator, release ...func() error) (*ownedApplicationSession, error) {
	if b.pid <= 0 || b.generation == 0 || !b.started.IsZero() || auth == nil {
		return nil, errors.New("application host: incomplete native occurrence")
	}
	if err := ownedApplicationLaunchContext(b); err != nil {
		return nil, err
	}
	return newOwnedApplicationSessionState(b, in, out, guard, auth, release...)
}

func (p *ownedApplicationProcess) check(ctx context.Context, b ownedApplicationBinding) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.checkLocked(ctx, b)
}

func (p *ownedApplicationProcess) checkLocked(ctx context.Context, b ownedApplicationBinding) error {
	expected := p.binding
	// The service-issued instance is frozen by the shared Announce owner.
	expected.instance = b.instance
	if p.pin == nil || b != expected || b.pid <= 0 || b.generation == 0 || !b.started.IsZero() {
		return errors.New("application host: changed native occurrence binding")
	}
	if err := p.image.Admit(ctx); err != nil {
		return err
	}
	live, err := p.pin.Alive()
	if err != nil {
		return err
	}
	if !live {
		return identity.ErrPeerGone
	}
	peer, err := p.pin.Peer()
	if err != nil {
		return err
	}
	u, err := peer.User.AtLeast(identity.ProofKernel)
	if err != nil {
		return err
	}
	process, err := peer.Process.AtLeast(identity.ProofBound)
	if err != nil {
		return err
	}
	account, err := u.Account()
	if err != nil {
		return err
	}
	session, ok := applicationSession(peer)
	if !ok || account != b.account || session != b.desktop || process.PID != b.pid || process.Generation != b.generation || !process.StartTime.IsZero() {
		return identity.ErrPeerMoved
	}
	if err := p.runsImage(); err != nil {
		return err
	}
	return ctx.Err()
}

func (p *ownedApplicationProcess) close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pin == nil {
		return nil
	}
	err := errors.Join(p.pin.Close(), p.image.Close())
	p.pin = nil
	return err
}
