package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-watch/go"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// stuckFirstRead answers its first host read only once the test releases
// it, whatever the caller's deadline says, as a helper call held in the
// system.
type stuckFirstRead struct {
	*standInIntegration
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (s *stuckFirstRead) host(ctx context.Context, name string) (hostFacts, error) {
	first := false
	s.once.Do(func() { first = true })
	if first {
		close(s.entered)
		<-s.release
		return hostFacts{}, errors.New("the held call ended")
	}
	return s.standInIntegration.host(ctx, name)
}

// shortStartCheck gives the start check a short budget for the test.
func shortStartCheck(t *testing.T) {
	t.Helper()
	saved := startCheckBudget
	startCheckBudget = 50 * time.Millisecond
	t.Cleanup(func() { startCheckBudget = saved })
}

// lateCheckRun is a connection check pass in the runtime's recheck worker
// over one installed integration, with an Apps page that opens.
func lateCheckRun(t *testing.T, host *applicationsHost, run *removalRun) (*watch.Recheck, <-chan struct{}) {
	t.Helper()
	root := filepath.Dir(filepath.Dir(run.program))
	saved := oasetup.IntegrationMachineRoot
	oasetup.IntegrationMachineRoot = func() string { return root }
	t.Cleanup(func() { oasetup.IntegrationMachineRoot = saved })
	worker := watch.NewRecheck(t.Context(), 0, host.checkInstalledIntegrations)
	passes := make(chan struct{}, 16)
	worker.After = func() { passes <- struct{}{} }
	run.d.integrationRecheck = worker.Request
	run.d.connectionsOpened = host.pageOpened
	return worker, passes
}

// awaitPass waits for the end of one pass within the test's deadline.
func awaitPass(t *testing.T, passes <-chan struct{}, what string) {
	t.Helper()
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	select {
	case <-passes:
	case <-ctx.Done():
		t.Fatalf("%s never ended", what)
	}
}

// A connection check whose step never returns holds up no later pass: the
// pass ends with the check's budget, and an opening of the Apps page starts
// a fresh pass whose check reads the app connected.
func TestACheckThatNeverReturnsHoldsUpNoLaterPass(t *testing.T) {
	run, host, stand := connectAppRun(t, "")
	stand.settings = stand.helper
	shortStartCheck(t)
	stuck := &stuckFirstRead{standInIntegration: stand, entered: make(chan struct{}), release: make(chan struct{})}
	host.integrationCalls = stuck
	worker, passes := lateCheckRun(t, host, run)
	t.Cleanup(func() {
		// The held call ends and writes its own no-answer; the test's
		// folders stay until it has.
		close(stuck.release)
		for {
			records, changed := run.d.connections.read()
			if r := records["oa-codex-integration"]; !r.Checked {
				return
			}
			<-changed
		}
	})
	worker.Request()
	awaitPass(t, passes, "the pass with the held check")
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		awaitPass(t, passes, "the pass the Apps page asked for")
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateConnected {
		t.Fatalf("after the Apps page opened: %+v", row)
	}
}
