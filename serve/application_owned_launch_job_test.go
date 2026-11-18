package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// recordedTree is a launch tree whose processes end when ended closes.
type recordedTree struct {
	mu       sync.Mutex
	ended    chan struct{}
	stopped  bool
	released bool
}

func (r *recordedTree) WaitTree(ctx context.Context) error {
	select {
	case <-r.ended:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *recordedTree) Stop() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.stopped {
		r.stopped = true
		close(r.ended)
	}
	return nil
}

func (r *recordedTree) Release() {
	r.mu.Lock()
	r.released = true
	r.mu.Unlock()
}

func (r *recordedTree) state() (stopped, released bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopped, r.released
}

// RIGHTS-R23, revocation ruling 2026-11-26 item 3: a refused woken turn's
// recheck returns once its session has closed and its launch's tree holds
// no process. A tree that empties is waited for; one that does not is
// stopped at the recheck's deadline. The tree is released once the launch
// owner and the turn have both let go, whichever is last, and a turn that
// ends on its own lets its launch go untouched.
func TestARefusedTurnWaitsForItsLaunchAndStopsItAtTheDeadline(t *testing.T) {
	run := func(t *testing.T, tree *recordedTree) (*wokenTurn, *ownedLaunch, func() error, func()) {
		owned := &ownedMessageStarts{}
		launch := newOwnedLaunch(tree)
		lifetime, cancel := context.WithCancel(t.Context())
		refused := false
		var mu sync.Mutex
		turn, release := owned.holdTurn(messageStartTurn{}, func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			if refused {
				return errors.New("start permit withdrawn")
			}
			return nil
		}, cancel)
		owned.attachLaunch(turn, launch)
		go func() {
			<-lifetime.Done()
			release()
		}()
		revoke := func() error {
			mu.Lock()
			refused = true
			mu.Unlock()
			ctx, stop := context.WithTimeout(t.Context(), 300*time.Millisecond) // product wait: the revoke's deadline, at which a launch still running is stopped.
			defer stop()
			return owned.recheckTurns(ctx)
		}
		return turn, launch, revoke, cancel
	}

	t.Run("a launch that ends is waited for", func(t *testing.T) {
		tree := &recordedTree{ended: make(chan struct{})}
		_, launch, revoke, _ := run(t, tree)
		close(tree.ended)
		if err := revoke(); err != nil {
			t.Fatal(err)
		}
		if stopped, released := tree.state(); stopped || released {
			t.Fatalf("an ended launch was stopped %v, released %v while its owner held it", stopped, released)
		}
		launch.drop()
		if _, released := tree.state(); !released {
			t.Fatal("the launch was not released once its owner let go")
		}
	})
	t.Run("a launch still running is stopped at the deadline", func(t *testing.T) {
		tree := &recordedTree{ended: make(chan struct{})}
		_, launch, revoke, _ := run(t, tree)
		launch.drop()
		if err := revoke(); err != nil {
			t.Fatal(err)
		}
		if stopped, released := tree.state(); !stopped || !released {
			t.Fatalf("a running launch at the revoke's deadline: stopped %v, released %v", stopped, released)
		}
	})
	t.Run("a turn that ends on its own lets its launch go", func(t *testing.T) {
		tree := &recordedTree{ended: make(chan struct{})}
		turn, launch, _, cancel := run(t, tree)
		cancel()
		<-turn.done
		launch.drop()
		if stopped, released := tree.state(); stopped || !released {
			t.Fatalf("a turn that ended on its own: stopped %v, released %v", stopped, released)
		}
	})
}

type failedTurnExit struct {
	waiting chan struct{}
	report  chan struct{}
	failure error
}

func (t failedTurnExit) WaitTree(ctx context.Context) error {
	close(t.waiting)
	select {
	case <-t.report:
		return t.failure
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t failedTurnExit) Stop() error { return t.failure }
func (t failedTurnExit) Release()    {}

func TestPersonStopJoinsTheExactPendingRightsSettlement(t *testing.T) {
	ctx, end := testWaitContext(t, t.Context())
	defer end()
	now := time.Now()
	owner := &ownedMessageStarts{d: &applicationDirectory{now: func() time.Time { return now }}}
	expires := now.Add(time.Hour)
	id := messageStartTurn{message: "record:token", attempt: "attempt", expiresUnixMs: expires.UnixMilli()}
	lifetime, cancel := context.WithCancel(ctx)
	defer cancel()
	cancellation := make(chan struct{}, 2)
	turn, release := owner.holdTurn(id, func(context.Context) error { return errors.New("permit withdrawn") }, func() {
		cancel()
		cancellation <- struct{}{}
	})
	go func() { <-lifetime.Done(); release() }()
	failure := errors.New("launch exit could not be proved")
	tree := failedTurnExit{waiting: make(chan struct{}), report: make(chan struct{}), failure: failure}
	launch := newOwnedLaunch(tree)
	defer launch.drop()
	owner.attachLaunch(turn, launch)
	withdrawal := make(chan error, 1)
	go func() { withdrawal <- owner.recheckTurns(ctx) }()
	select {
	case <-tree.waiting:
	case <-ctx.Done():
		t.Fatal("the withdrawal never reached the launch after the session closed")
	}
	<-cancellation
	stopped := make(chan error, 1)
	go func() { stopped <- owner.stopTurn(ctx, id) }()
	select {
	case <-cancellation:
	case early := <-stopped:
		t.Fatal("the stop missed the exact launch still being settled", early)
	case <-ctx.Done():
		t.Fatal("the stop never reached the already cancelled turn")
	}
	close(tree.report)
	for _, result := range []<-chan error{withdrawal, stopped} {
		select {
		case err := <-result:
			if !errors.Is(err, failure) {
				t.Fatal("the failed launch settlement was lost", err)
			}
		case <-ctx.Done():
			t.Fatal("launch settlement did not return")
		}
	}
	// The failed launch has left the active-turn map. Later exact callers
	// still cannot confirm exit, and a different attempt owns no such failure.
	for range 2 {
		if err := owner.stopTurn(ctx, id); !errors.Is(err, failure) {
			t.Fatal("an exact stop after the failed settlement lost the failure", err)
		}
	}
	replacement := id
	replacement.attempt = "another-attempt"
	if err := owner.stopTurn(ctx, replacement); err != nil {
		t.Fatal("the failure crossed to a different attempt", err)
	}
	now = expires
	if err := owner.stopTurn(ctx, replacement); err == nil {
		t.Fatal("expiry did not fence the absent launch")
	}
	if len(owner.turnExitFailures) != 0 {
		t.Fatal("the expired failure was retained")
	}
	if err := owner.stopTurn(ctx, id); err == nil {
		t.Fatal("the expired failure was counted as confirmed exit")
	}
}
