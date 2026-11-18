package main

import (
	"context"
	"errors"
	"sync"
	"time"
)

// launchTree is what holds every process an owned launch started: its own
// supervision job on Windows (supervision.RetainedProcess), its process
// group on macOS.
type launchTree interface {
	// WaitTree returns once the tree holds no process, or with ctx's error.
	WaitTree(ctx context.Context) error
	// Stop ends every process of the tree.
	Stop() error
	// Release lets go of the tree; its processes keep running.
	Release()
}

// ownedLaunch is an owned launch's tree with its holders: the launch owner
// until the launcher has exited, and a woken turn until its authority check
// has settled (recheckTurns). The tree is released when the last holder
// drops it.
type ownedLaunch struct {
	mu    sync.Mutex
	tree  launchTree
	holds int
}

func newOwnedLaunch(tree launchTree) *ownedLaunch {
	if tree == nil {
		return nil
	}
	return &ownedLaunch{tree: tree, holds: 1}
}

// keep adds a holder and reports false once the tree was released.
func (l *ownedLaunch) keep() bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holds == 0 {
		return false
	}
	l.holds++
	return true
}

// drop removes one holder and releases the tree after the last.
func (l *ownedLaunch) drop() {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holds == 0 {
		return
	}
	if l.holds--; l.holds == 0 {
		l.tree.Release()
	}
}

// settle waits until the tree holds no process, bounded by ctx, and stops it
// when ctx ends first. A tree stopped at the deadline whose processes have
// exited settles; a stop that failed, or whose processes outlived
// launchStopWait, is an error.
func (l *ownedLaunch) settle(ctx context.Context) error {
	if l == nil {
		return nil
	}
	err := l.tree.WaitTree(ctx)
	if err == nil {
		return nil
	}
	if stopErr := l.stop(); stopErr != nil {
		return errors.Join(err, stopErr)
	}
	return nil
}

// launchStopWait bounds the wait for a stopped launch's processes to exit:
// the force time supervision gives a stopped tree.
const launchStopWait = 5 * time.Second

// stop ends every process of the tree and returns once they have exited, at
// most launchStopWait later. The caller holds the launch.
func (l *ownedLaunch) stop() error {
	if l == nil {
		return nil
	}
	if err := l.tree.Stop(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), launchStopWait)
	defer cancel()
	return l.tree.WaitTree(ctx)
}
