package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"sync/atomic"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
)

// restartedV3WithRunningCopy is the native applications host after a
// restart: the runtime owns no session of the fixture app, and one copy of
// its program from before the restart runs without a presence lease.
func restartedV3WithRunningCopy(t *testing.T) (f *applicationV3GatewayFixture, starts *atomic.Int32, scanned chan struct{}) {
	t.Helper()
	f = newApplicationV3GatewayFixture(t)
	f.g.mu.Lock()
	delete(f.g.owned, "fixture")
	f.g.mu.Unlock()
	f.g.directory.mu.Lock()
	for id, lease := range f.g.directory.instances {
		if lease.application == "fixture" {
			f.g.directory.removeInstanceLocked(id)
		}
	}
	f.g.directory.mu.Unlock()
	starts = new(atomic.Int32)
	// startAttempt marks the open reaching the start of a new copy.
	f.g.directory.startAttempt = func(string, bool) { starts.Add(1) }
	running := identity.Process{PID: 4243, StartTime: f.g.directory.opened.Add(-time.Minute)}
	listed, watched := reconnectStartProcesses, watchReconnectEnd
	t.Cleanup(func() { reconnectStartProcesses, watchReconnectEnd = listed, watched })
	scanned = make(chan struct{})
	reconnectStartProcesses = func(_ context.Context, program string) ([]identity.Process, error) {
		if !oasetup.SamePrograms(program, f.subject.Program) {
			t.Errorf("listed the processes of %q, the app's program is %q", program, f.subject.Program)
		}
		close(scanned)
		return []identity.Process{running}, nil
	}
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	watchReconnectEnd = func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error) { return ended, nil, nil }
	return f, starts, scanned
}

// An open after a restart finds the app's copy from before the restart,
// which then announces itself. The open answers as it does for any copy the
// runtime does not own, and nothing is started.
func TestApplicationV3OpenAfterRestartWaitsForTheRunningCopy(t *testing.T) {
	f, starts, scanned := restartedV3WithRunningCopy(t)
	ctx, stop := testWaitContext(t, t.Context())
	defer stop()
	k, err := f.g.load(ctx, nil, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		s   *ownedApplicationSession
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		s, _, err := f.g.beginOwnedApplicationAs(ctx, f.subject.Account, func() (string, bool) { return "desktop", true }, k, f.subject.Program)
		answers <- answer{s, err}
	}()
	select {
	case <-scanned:
	case <-ctx.Done():
		t.Fatal("the open read no running copy")
	}
	if n := starts.Load(); n != 0 {
		t.Fatalf("the open started %d copies beside the running one", n)
	}
	if out := f.g.directory.announce(ctx, f.subject, legacy.ApplicationPresence{Application: "fixture", LeaseMs: 60000}); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	got := <-answers
	if got.s != nil || got.err == nil || got.err.Error() != "owned_host" || starts.Load() != 0 {
		t.Fatalf("the open answered %v, %v after %d starts", got.s != nil, got.err, starts.Load())
	}
}

// The copy from before the restart never announces itself. The open waits
// for part of its caller's time and starts the app inside the rest.
func TestApplicationV3OpenAfterRestartStartsWhenTheRunningCopyStaysSilent(t *testing.T) {
	f, starts, _ := restartedV3WithRunningCopy(t)
	ctx, stop := testWaitContext(t, t.Context())
	defer stop()
	k, err := f.g.load(ctx, nil, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	budget, cancel := context.WithTimeout(ctx, silentCopyReadiness)
	defer cancel()
	_, _, openErr := f.g.beginOwnedApplicationAs(budget, f.subject.Account, func() (string, bool) { return "desktop", true }, k, f.subject.Program)
	if starts.Load() != 1 {
		t.Fatalf("the open beside a silent copy started %d times and answered %v", starts.Load(), openErr)
	}
}
