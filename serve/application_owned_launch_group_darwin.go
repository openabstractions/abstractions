//go:build darwin

package main

import (
	"context"
	"errors"
	"sync/atomic"
	"syscall"
)

// processGroup is an owned launch's tree on macOS: the process group its
// launcher leads (Setpgid). macOS reports no event when a group empties, so
// WaitTree waits for the launcher's exit and then reads whether any member
// is left; one that is left has outlived the launcher that acted with the
// turn's authority, and the caller stops it. A member that leaves the group
// with setsid is out of its reach: the group bounds the launch the way
// macOS allows.
type processGroup struct {
	id     int
	exited <-chan struct{}
	// killed is set once Stop signalled the group; SIGKILL cannot be
	// caught, and the group's members end with it.
	killed atomic.Bool
}

// errGroupOutlived reports members left in a group whose launcher exited.
var errGroupOutlived = errors.New("application host: the launch's processes outlived its launcher")

func (g *processGroup) WaitTree(ctx context.Context) error {
	select {
	case <-g.exited:
	case <-ctx.Done():
		return ctx.Err()
	}
	if g.killed.Load() || errors.Is(syscall.Kill(-g.id, 0), syscall.ESRCH) {
		return nil
	}
	return errGroupOutlived
}

// Stop signals every member of the group the launcher made; a group already
// empty is stopped. A group probed empty is not signalled again, so a later
// group that reuses its id is never reached.
func (g *processGroup) Stop() error {
	if g.killed.Load() {
		return nil
	}
	if errors.Is(syscall.Kill(-g.id, 0), syscall.ESRCH) {
		g.killed.Store(true)
		return nil
	}
	if err := syscall.Kill(-g.id, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	g.killed.Store(true)
	return nil
}

func (g *processGroup) Release() {}
