package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// While another caller holds the applications directory, as a slow trust
// check does, the Apps page's read answers the rows it drew last.
func TestAHeldDirectoryStillAnswersTheAppsRows(t *testing.T) {
	run := newRemovalRun(t)
	panel := func() error { return nil }
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	first := run.d.observeConnections(t.Context(), run.panel, "", 0, panel)
	if first.Outcome != applications.OutcomePage || len(first.Applications) != 1 {
		t.Fatalf("first read: %+v", first)
	}
	run.d.mu.Lock()
	held := run.d.observeConnections(t.Context(), run.panel, "", 0, panel)
	run.d.mu.Unlock()
	if held.Outcome != applications.OutcomePage || len(held.Applications) != 1 || held.Applications[0].Title != "ComfyUI" {
		t.Fatalf("the read under a held directory: %+v", held)
	}
}

// A reader of the Apps page while another caller holds the directory, as
// Turn on's settings write does, gets a row changed since the last drawn
// snapshot when the directory is released, long before its own bound: a
// first read and a reader waiting for a change alike.
func TestAHeldDirectoryWakesTheWaitingAppsReaderAtItsRelease(t *testing.T) {
	run := newRemovalRun(t)
	panel := func() error { return nil }
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	run.d.connections.update("comfyui", func(r *appConnection) { r.InProgress = true })
	first := run.d.observeConnections(t.Context(), run.panel, "", 0, panel)
	if len(first.Applications) != 1 || first.Applications[0].State != applications.ConnectionStateConnecting {
		t.Fatalf("the row while connecting: %+v", first)
	}
	if !run.d.lock(t.Context()) {
		t.Fatal("the directory did not lock")
	}
	run.d.connections.update("comfyui", func(r *appConnection) { r.InProgress, r.Checked, r.Connected = false, true, true })
	// The rows drawn before the change are not answered: a read whose
	// caller has left while the directory is held gets no rows.
	left, leave := context.WithCancel(t.Context())
	leave()
	if page := run.d.observeConnections(left, run.panel, "", 0, panel); page.Outcome == applications.OutcomePage {
		run.d.unlock()
		t.Fatalf("a read under the held directory answered the rows drawn before the change: %+v", page)
	}
	answers := make(chan applications.ApplicationConnectionPage, 2)
	for _, cursor := range []string{"", first.Cursor} {
		go func() {
			answers <- run.d.observeConnections(t.Context(), run.panel, cursor, time.Hour.Milliseconds(), panel)
		}()
	}
	run.d.unlock()
	for range 2 {
		if page := <-answers; len(page.Applications) != 1 || page.Applications[0].State != applications.ConnectionStateConnected {
			t.Fatalf("a reader of the changed row: %+v", page)
		}
	}
}

// A trust check that fails for a cause that does not pass by itself is
// answered after one read, with its cause, and nothing is granted.
func TestALastingTrustErrorIsAnsweredAtOnce(t *testing.T) {
	d := &applicationDirectory{}
	cause := errors.New("the signature is malformed")
	reads := 0
	err := d.protectedNameWaits(t.Context(), "C:/apps/example.exe", "oa-example", func(context.Context) error { reads++; return cause })
	if !errors.Is(err, oasetup.ErrTrustNotRead) || reads != 1 {
		t.Fatalf("a lasting cause: %v after %d reads", err, reads)
	}
}

// Two readers of the same program that ask while its check runs share that
// one check; a reader after it ended runs a new one.
func TestTwoReadsOfAProgramCheckItsSignatureOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		checks := &imageTrustChecks{running: map[string]*imageTrustCheck{}}
		var runs atomic.Int32
		release := make(chan struct{})
		run := func(ctx context.Context, _ string) error {
			runs.Add(1)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		answers := make(chan error, 2)
		for range 2 {
			go func() { answers <- checks.check(t.Context(), "C:/apps/example.exe", run) }()
			synctest.Wait()
		}
		close(release)
		for range 2 {
			if err := <-answers; err != nil {
				t.Fatalf("a shared check: %v", err)
			}
		}
		if runs.Load() != 1 {
			t.Fatalf("two readers ran %d checks", runs.Load())
		}
		if err := checks.check(t.Context(), "C:/apps/example.exe", run); err != nil || runs.Load() != 2 {
			t.Fatalf("a later read keeps no verdict: %v after %d checks", err, runs.Load())
		}
	})
}

// An Apps page read that takes a free directory carries its context to the
// unlock, which then runs the box-own refresh for a changed registration.
func TestAFreeDirectoryReadRefreshesBoxOwn(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	var refreshed atomic.Int32
	refresh := func(context.Context, string) bool { refreshed.Add(1); return false }
	run.d.boxOwnRefresh.Store(&refresh)
	run.d.mu.Lock()
	e := run.d.v3.entries["comfyui"]
	e.Revision += "-changed"
	run.d.v3.entries["comfyui"] = e
	run.d.mu.Unlock()
	if _, _, err := run.d.connectionsSnapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	if refreshed.Load() != 1 {
		t.Fatalf("the read ran %d box-own refreshes", refreshed.Load())
	}
}
