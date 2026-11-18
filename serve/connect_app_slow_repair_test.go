package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
)

// slowRepair is a helper whose repair runs until the test releases it. A
// caller that gives up cuts the repair, as a cut helper call does.
type slowRepair struct {
	*standInIntegration
	mu      sync.Mutex
	started int
	entered chan struct{}
	release chan struct{}
}

func (s *slowRepair) command(ctx context.Context, name, tool string) (appmodel.CommandResult, error) {
	if tool != integrationConnectionUpdate {
		return s.standInIntegration.command(ctx, name, tool)
	}
	s.mu.Lock()
	s.started++
	if s.started == 1 {
		close(s.entered)
	}
	s.mu.Unlock()
	select {
	case <-s.release:
		return s.standInIntegration.command(ctx, name, tool)
	case <-ctx.Done():
		return appmodel.CommandResult{}, errors.New("the helper call was cut")
	}
}

// A repair that needs longer than the start check's budget runs to its end:
// the row never reads that the helper did not answer, a second check starts
// no second repair, and the repair's end connects the row.
func TestARepairLongerThanTheCheckKeepsATrueRow(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Users\person\AppData\Local\OpenAbstractions\old\oa-codex-integration.exe`)
	shortStartCheck(t)
	host.repairReadiness = untilTheTestEnds(t)
	slow := &slowRepair{standInIntegration: stand, entered: make(chan struct{}), release: make(chan struct{})}
	host.integrationCalls = slow
	released := false
	t.Cleanup(func() {
		if !released {
			close(slow.release)
		}
	})
	host.checkWithin(t.Context(), "oa-codex-integration")
	<-slow.entered
	host.checkWithin(t.Context(), "oa-codex-integration")
	records, _ := run.d.connections.read()
	if r := records["oa-codex-integration"]; r.CheckReason != "" || r.Failure != "" {
		t.Fatalf("while the repair runs the row reads %+v", r)
	}
	slow.mu.Lock()
	started := slow.started
	slow.mu.Unlock()
	if started != 1 {
		t.Fatalf("%d repairs started", started)
	}
	close(slow.release)
	released = true
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	for {
		if row := connectionRowOf(t, run); row.State == applications.ConnectionStateConnected {
			return
		}
		_, changed := run.d.connections.read()
		if row := connectionRowOf(t, run); row.State == applications.ConnectionStateConnected {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatal("the repair's end never connected the row")
		}
	}
}

// silentRepair is a helper that never answers its repair.
type silentRepair struct {
	*standInIntegration
	entered chan struct{}
	once    sync.Once
}

func (s *silentRepair) command(ctx context.Context, name, tool string) (appmodel.CommandResult, error) {
	if tool != integrationConnectionUpdate {
		return s.standInIntegration.command(ctx, name, tool)
	}
	s.once.Do(func() { close(s.entered) })
	<-ctx.Done()
	return appmodel.CommandResult{}, ctx.Err()
}

// rowSettles waits within the test's deadline until the app's record
// satisfies done.
func rowSettles(t *testing.T, run *removalRun, done func(appConnection) bool) appConnection {
	t.Helper()
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Second))
		defer cancel()
	}
	for {
		records, changed := run.d.connections.read()
		if r := records["oa-codex-integration"]; done(r) {
			return r
		}
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("the row never settled: %+v", records["oa-codex-integration"])
		}
	}
}

// A repair whose helper never answers ends at the helper's declared
// readiness deadline, and the row says the helper did not answer.
func TestARepairWhoseHelperNeverAnswersEndsAtItsReadiness(t *testing.T) {
	run, host, stand := connectAppRun(t, `C:\Users\person\AppData\Local\OpenAbstractions\old\oa-codex-integration.exe`)
	shortStartCheck(t)
	host.repairReadiness = func(string) time.Duration { return 2 * startCheckBudget }
	silent := &silentRepair{standInIntegration: stand, entered: make(chan struct{})}
	host.integrationCalls = silent
	host.checkWithin(t.Context(), "oa-codex-integration")
	<-silent.entered
	r := rowSettles(t, run, func(r appConnection) bool { return !r.InProgress })
	if r.CheckReason != "Its OpenAbstractions helper did not answer." {
		t.Fatalf("after the readiness deadline the row reads %+v", r)
	}
}

// Turn off pressed while a repair runs wins: the repair writes no
// connected row, and the removal after it takes the entry out.
func TestTurnOffDuringARepairLeavesNothingOfOurs(t *testing.T) {
	run, host, stand, removal := turnOffRun(t)
	lines := &recordSink{}
	run.policy.elevated.logs = lines
	stand.settings = `C:\Users\person\AppData\Local\OpenAbstractions\old\oa-codex-integration.exe`
	shortStartCheck(t)
	host.repairReadiness = untilTheTestEnds(t)
	slow := &slowRepair{standInIntegration: stand, entered: make(chan struct{}), release: make(chan struct{})}
	host.integrationCalls = slow
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	}()
	<-slow.entered
	if out := run.turnOff(host, "oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	close(slow.release)
	<-ended
	<-removal.started
	close(removal.release)
	host.removals.runs.Wait()
	if removal.runs != 1 {
		t.Fatalf("the removal ran %d times", removal.runs)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateTurnedOff {
		t.Fatalf("row after the repair and the removal: %+v", row)
	}
	lines.mu.Lock()
	defer lines.mu.Unlock()
	for _, r := range lines.records {
		if r.Attrs["oa_event"] == "application.connection.repaired" {
			t.Fatalf("a repair the person turned off wrote %q", r.Msg)
		}
	}
}

// untilTheTestEnds is a readiness deadline that lasts the test.
func untilTheTestEnds(t *testing.T) func(string) time.Duration {
	return func(string) time.Duration {
		deadline, _ := t.Deadline()
		return time.Until(deadline)
	}
}

// heldRead holds its first host read until the test releases it.
type heldRead struct {
	*standInIntegration
	once    sync.Once
	entered chan struct{}
	release chan struct{}
}

func (s *heldRead) host(ctx context.Context, name string) (hostFacts, error) {
	first := false
	s.once.Do(func() { first = true })
	if first {
		close(s.entered)
		<-s.release
	}
	return s.standInIntegration.host(ctx, name)
}

// A Turn off whose removal takes the lock before a repair that waits for
// it wins: the repair writes nothing back into the app's settings.
func TestARepairAfterTurnOffsRemovalWritesNothingBack(t *testing.T) {
	run, host, stand, removal := turnOffRun(t)
	stand.settings = `C:\Users\person\AppData\Local\OpenAbstractions\old\oa-codex-integration.exe`
	host.repairReadiness = untilTheTestEnds(t)
	held := &heldRead{standInIntegration: stand, entered: make(chan struct{}), release: make(chan struct{})}
	host.integrationCalls = held
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		host.checkApp(t.Context(), run.d.owner, "oa-codex-integration")
	}()
	<-held.entered
	if out := run.turnOff(host, "oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	<-removal.started
	close(held.release)
	close(removal.release)
	host.removals.runs.Wait()
	<-ended
	stand.mu.Lock()
	defer stand.mu.Unlock()
	if stand.updates != 0 {
		t.Fatalf("the repair wrote the entry back %d times after the removal", stand.updates)
	}
	records, _ := run.d.connections.read()
	if r := records["oa-codex-integration"]; r.Checked && r.Connected {
		t.Fatalf("after Turn off the repair recorded the app connected: %+v", r)
	}
}
