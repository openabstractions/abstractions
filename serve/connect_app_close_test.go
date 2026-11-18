package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/listen"
)

// joinPressWork has the test's end wait for the work a press started after
// its answer, as the runtime's Close waits for it.
func joinPressWork(t *testing.T, h *applicationsHost) *applicationsHost {
	t.Helper()
	t.Cleanup(h.workers.Wait)
	return h
}

// closableHost gives a test host the lifetime and listener Close ends.
func closableHost(h *applicationsHost) *applicationsHost {
	h.ctx, h.cancel = context.WithCancel(context.Background())
	h.listener = closedListener{}
	return h
}

type closedListener struct{}

func (closedListener) Accept() (listen.Conn, error) { return nil, errors.New("closed") }
func (closedListener) Close() error                 { return nil }

// hangingIntegration is a helper that does not answer connection.update
// until its call's context ends.
type hangingIntegration struct {
	*standInIntegration
	entered  chan struct{}
	calls    atomic.Int32
	returned atomic.Int32
}

func (s *hangingIntegration) command(ctx context.Context, name, tool string) (appmodel.CommandResult, error) {
	if tool != integrationConnectionUpdate {
		return s.standInIntegration.command(ctx, name, tool)
	}
	s.calls.Add(1)
	defer s.returned.Add(1)
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return appmodel.CommandResult{}, ctx.Err()
}

// A runtime stops while Turn off takes the entry out of the app's
// settings. Close waits for the removal, and nothing about it is recorded.
func TestCloseWaitsForTurnOffRemoval(t *testing.T) {
	run, host, _, removal := turnOffRun(t)
	closableHost(host)
	if out := run.turnOff(host, "oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	<-removal.started
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	if host.removals.pending["oa-codex-integration"] {
		t.Fatal("Close returned while the removal still ran")
	}
	if row := connectionRowOf(t, run); row.State == applications.ConnectionStateFailed || row.Reason != "" {
		t.Fatalf("the stop was recorded: %+v", row)
	}
}

// A runtime stops while a connection write waits for a helper that does not
// answer, and a second write waits for the first one's lock. The stop ends
// both, records no failure, and the next start's check connects the app.
func TestAStopIsNoConnectionFailure(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	closableHost(host)
	hang := &hangingIntegration{standInIntegration: stand, entered: make(chan struct{}, 1)}
	host.integrationCalls = hang
	done := make(chan error, 2)
	for range 2 {
		if !host.reserveWorker() {
			t.Fatal("no worker place")
		}
		go func() {
			defer host.workers.Done()
			done <- host.connectApp(host.ctx, run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn)
		}()
	}
	<-hang.entered
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("a connection write after the stop: %v", err)
		}
	}
	if row := connectionRowOf(t, run); row.State == applications.ConnectionStateFailed || row.Reason != "" {
		t.Fatalf("the stop was recorded: %+v", row)
	}
	file := run.d.connections.file
	run.d.connections = appConnections{}
	run.d.connections.open(file)
	if row := connectionRowOf(t, run); row.State == applications.ConnectionStateFailed {
		t.Fatalf("after the next start, before its check: %+v", row)
	}
	next := joinPressWork(t, &applicationsHost{directory: run.d, integrationCalls: stand})
	next.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the next start's check: %+v", row)
	}
}
