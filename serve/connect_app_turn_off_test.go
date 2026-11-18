package main

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// standInRemoval stands in for the installed image's removal run: it
// counts runs, records the order of removals and updates, and holds each
// run until released.
type standInRemoval struct {
	mu      sync.Mutex
	runs    int
	order   []string
	started chan struct{}
	release chan struct{}
	fail    error
}

func newStandInRemoval() *standInRemoval {
	return &standInRemoval{started: make(chan struct{}, 4), release: make(chan struct{})}
}

func (s *standInRemoval) remove(ctx context.Context, _ string) error {
	s.mu.Lock()
	s.runs++
	s.mu.Unlock()
	s.started <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	s.mu.Lock()
	s.order = append(s.order, "remove")
	s.mu.Unlock()
	return s.fail
}

func turnOffRun(t *testing.T) (*removalRun, *applicationsHost, *standInIntegration, *standInRemoval) {
	t.Helper()
	run, host, stand := connectAppRun(t, "")
	removal := newStandInRemoval()
	host.connectionRemove = removal.remove
	host.v3 = &applicationV3Gateway{directory: run.d, policy: run.policy}
	return run, host, stand, removal
}

func (run *removalRun) turnOff(host *applicationsHost, name string) applications.Change {
	run.t.Helper()
	request := applications.ChangeRequest{Application: name, ExpectedRevision: run.d.v3.entries[name].Revision}
	return host.turnOff(run.t.Context(), run.panel, request, func() error { return nil })
}

// Turn off answers at once, then runs the installed image's removal once in
// the background; a second press meanwhile starts no second run.
func TestTurnOffRemovesTheAppEntry(t *testing.T) {
	run, host, _, removal := turnOffRun(t)
	lines := &recordSink{}
	run.policy.elevated.logs = lines
	if out := run.turnOff(host, "oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	<-removal.started
	host.removeEntryAfterTurnOff(t.Context(), "oa-codex-integration", "Codex")
	close(removal.release)
	host.removals.runs.Wait()
	if removal.runs != 1 {
		t.Fatalf("two presses ran the removal %d times", removal.runs)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateTurnedOff {
		t.Fatalf("row after the removal: %+v", row)
	}
	lines.mu.Lock()
	defer lines.mu.Unlock()
	for _, r := range lines.records {
		if r.Attrs["oa_event"] == "application.connection.remove_failed" {
			t.Fatalf("a removal that worked wrote %q", r.Msg)
		}
	}
}

// A removal that fails writes one Activity line naming the app, and the
// row still reads Turned off.
func TestTurnOffRemoveFailureWritesOneActivityLine(t *testing.T) {
	run, host, _, removal := turnOffRun(t)
	lines := &recordSink{}
	run.policy.elevated.logs = lines
	removal.fail = errors.New("the stand-in's settings are read-only")
	close(removal.release)
	if out := run.turnOff(host, "oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	host.removals.runs.Wait()
	var words []string
	lines.mu.Lock()
	for _, r := range lines.records {
		if r.Attrs["oa_event"] == "application.connection.remove_failed" {
			words = append(words, r.Msg)
		}
	}
	lines.mu.Unlock()
	if len(words) != 1 || words[0] != "OpenAbstractions couldn't take its entry out of Codex's settings." {
		t.Fatalf("Activity after a failed removal: %q", words)
	}
	if row := connectionRowOf(t, run); row.State != applications.ConnectionStateTurnedOff {
		t.Fatalf("row after a failed removal: %+v", row)
	}
}

// Turn on pressed while the removal runs connects after it: the entry is
// written after it was taken out.
func TestTurnOnDuringRemovalWins(t *testing.T) {
	run, host, stand, removal := turnOffRun(t)
	run.d.mu.RLock()
	kept := run.d.v3.files["oa-codex-integration"]
	run.d.mu.RUnlock()
	if out := run.turnOff(host, "oa-codex-integration"); out.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", out)
	}
	<-removal.started
	// Turn on takes the Turn off's record away and registers the app again
	// from its installed image before it connects.
	if result, ok := run.d.clearRemoval(t.Context(), "oa-codex-integration", ""); !ok || result.Outcome != applications.ConnectOutcomeApplied {
		t.Fatalf("Turn on's Connect of the removed app: %+v %v", result, ok)
	}
	run.d.mu.Lock()
	run.d.v3.files["oa-codex-integration"] = kept
	run.d.mu.Unlock()
	connected := make(chan error, 1)
	go func() {
		connected <- host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn)
	}()
	close(removal.release)
	if err := <-connected; err != nil {
		t.Fatal(err)
	}
	host.removals.runs.Wait()
	if removal.runs != 1 || len(removal.order) != 1 || stand.updates != 1 || stand.settings != stand.helper {
		t.Fatalf("Turn on during the removal: %d removals, %d updates, settings %q", removal.runs, stand.updates, stand.settings)
	}
}

// A removal whose turn comes after Turn on registered the app again leaves
// the entry in place.
func TestRemovalAfterTurnOnLeavesTheEntry(t *testing.T) {
	_, host, _, removal := turnOffRun(t)
	host.removeEntryAfterTurnOff(t.Context(), "oa-codex-integration", "Codex")
	host.removals.runs.Wait()
	if removal.runs != 0 {
		t.Fatalf("the removal ran for a registered app: %d", removal.runs)
	}
}
