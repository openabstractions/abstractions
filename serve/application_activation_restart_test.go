package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// activationReadinessMost is the longest readiness limit a recipe may name (application_descriptor.go).
const activationReadinessMost = 30 * time.Second

// silentCopyReadiness is a readiness limit shorter than the re-admission
// bound, so a start that waited for a silent copy until the bound would end
// as not ready.
const silentCopyReadiness = 4 * time.Second

// restartedWithRunningCopy is an activation fixture whose app has one copy
// running from before this runtime started that has not announced itself.
// ended closes when that copy exits.
func restartedWithRunningCopy(t *testing.T, readiness time.Duration) (d *applicationDirectory, app, caller rights.Subject, descriptor wire.ApplicationDescriptor, launches *atomic.Int32, ended chan struct{}) {
	d, _, app, descriptor = activationFixture(t, readiness)
	caller = rights.Subject{Account: app.Account, Program: app.Program + "-caller"}
	d.decide = func(context.Context, rights.Subject, string, string) (bool, error) { return true, nil }
	launches = new(atomic.Int32)
	d.launch = func(context.Context, string, []string) error { launches.Add(1); return nil }
	running := identity.Process{PID: 4242, StartTime: d.opened.Add(-time.Minute)}
	listed, watched := reconnectStartProcesses, watchReconnectEnd
	t.Cleanup(func() { reconnectStartProcesses, watchReconnectEnd = listed, watched })
	reconnectStartProcesses = func(_ context.Context, program string) ([]identity.Process, error) {
		if program != descriptor.Program {
			t.Errorf("listed the processes of %q, the app's program is %q", program, descriptor.Program)
		}
		return []identity.Process{running}, nil
	}
	ended = make(chan struct{})
	watchReconnectEnd = func(context.Context, identity.Process) (<-chan struct{}, <-chan error, error) { return ended, nil, nil }
	return d, app, caller, descriptor, launches, ended
}

// An app runs, the runtime restarts, and a start request arrives before the
// app has announced itself. The request waits; the running copy's
// announcement answers it, and no second process starts.
func TestActivationAfterRestartWaitsForTheRunningCopy(t *testing.T) {
	d, app, caller, descriptor, launches, _ := restartedWithRunningCopy(t, min(time.Until(testWaitDeadline(t)), activationReadinessMost))
	results := make(chan wire.ApplicationActivationResult, 1)
	go func() { results <- d.activate(t.Context(), caller, "editor") }()
	eventually(t, time.Until(testWaitDeadline(t)), "the start waiting for the running copy", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return launches.Load() > 0 || len(d.reconnect.startCandidates["editor"]) == 1 && d.reconnect.startCandidates["editor"][movedHelperProcessOf(identity.Process{PID: 4242, StartTime: d.opened.Add(-time.Minute)})].watched
	})
	if n := launches.Load(); n != 0 {
		t.Fatalf("the start launched %d copies beside the running one", n)
	}
	announced := d.announce(t.Context(), app, wire.ApplicationPresence{Application: "editor", Interfaces: []wire.ApplicationInterface{descriptor.Activation.Readiness}, LeaseMs: 60000})
	if announced.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(announced)
	}
	result := <-results
	if result.Outcome != wire.ApplicationActivationOutcomeReady || result.Instance != announced.Instance || result.Started || launches.Load() != 0 {
		t.Fatalf("result %+v after %d launches", result, launches.Load())
	}
}

// The running copy exits without announcing itself: the waiting start then
// launches the app once.
func TestActivationAfterRestartStartsOnceTheRunningCopyExits(t *testing.T) {
	d, app, caller, descriptor, launches, ended := restartedWithRunningCopy(t, min(time.Until(testWaitDeadline(t)), activationReadinessMost))
	results := make(chan wire.ApplicationActivationResult, 1)
	go func() { results <- d.activate(t.Context(), caller, "editor") }()
	eventually(t, time.Until(testWaitDeadline(t)), "the start waiting for the running copy", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return launches.Load() > 0 || d.reconnect.startScanned["editor"] && len(d.reconnect.startCandidates["editor"]) == 1
	})
	if n := launches.Load(); n != 0 {
		t.Fatalf("the start launched %d copies beside the running one", n)
	}
	close(ended)
	eventually(t, time.Until(testWaitDeadline(t)), "the launch after the copy exited", func() bool { return launches.Load() == 1 })
	announced := d.announce(t.Context(), app, wire.ApplicationPresence{Application: "editor", Interfaces: []wire.ApplicationInterface{descriptor.Activation.Readiness}, LeaseMs: 60000})
	result := <-results
	if result.Outcome != wire.ApplicationActivationOutcomeReady || result.Instance != announced.Instance || !result.Started || launches.Load() != 1 {
		t.Fatalf("result %+v after %d launches", result, launches.Load())
	}
}

// The running copy never announces itself, as an app without the
// OpenAbstractions plugin or an old copy does. The wait takes part of the
// start's time and the app is launched with the rest: the person gets the
// app, the way 0.9.0 opened it.
func TestActivationAfterRestartStartsWhenTheRunningCopyStaysSilent(t *testing.T) {
	d, app, caller, descriptor, launches, _ := restartedWithRunningCopy(t, silentCopyReadiness)
	results := make(chan wire.ApplicationActivationResult, 1)
	go func() { results <- d.activate(t.Context(), caller, "editor") }()
	eventually(t, time.Until(testWaitDeadline(t)), "the launch beside the silent copy", func() bool { return launches.Load() == 1 })
	announced := d.announce(t.Context(), app, wire.ApplicationPresence{Application: "editor", Interfaces: []wire.ApplicationInterface{descriptor.Activation.Readiness}, LeaseMs: 60000})
	result := <-results
	if result.Outcome != wire.ApplicationActivationOutcomeReady || result.Instance != announced.Instance || !result.Started || launches.Load() != 1 {
		t.Fatalf("result %+v after %d launches", result, launches.Load())
	}
}

// A start with the longest readiness limit beside a copy that never
// announces itself launches the app after the short wait for a copy from
// before the restart, well before half of its limit.
func TestActivationAfterRestartWaitsBrieflyForASilentCopy(t *testing.T) {
	d, app, caller, descriptor, launches, _ := restartedWithRunningCopy(t, activationReadinessMost)
	results := make(chan wire.ApplicationActivationResult, 1)
	began := time.Now()
	go func() { results <- d.activate(t.Context(), caller, "editor") }()
	eventually(t, time.Until(testWaitDeadline(t)), "the launch beside the silent copy", func() bool { return launches.Load() == 1 })
	if waited := time.Since(began); waited >= activationReadinessMost/2 {
		t.Fatalf("the start waited %v for the silent copy; the wait ends after %v", waited, copyFromBeforeWait)
	}
	if announced := d.announce(t.Context(), app, wire.ApplicationPresence{Application: "editor", Interfaces: []wire.ApplicationInterface{descriptor.Activation.Readiness}, LeaseMs: 60000}); announced.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(announced)
	}
	if result := <-results; result.Outcome != wire.ApplicationActivationOutcomeReady || !result.Started {
		t.Fatalf("result %+v", result)
	}
}

// A copy that a start found from before the restart leaves the app's chats
// alone: they do not count as reconnecting. The copy's exit wakes the
// directory once for the waiting start.
func TestACopyFoundForAStartLeavesTheChatsAlone(t *testing.T) {
	d, _, _, descriptor, _, ended := restartedWithRunningCopy(t, activationReadinessMost)
	helpers := reconnectHelperProcesses
	t.Cleanup(func() { reconnectHelperProcesses = helpers })
	reconnectHelperProcesses = func(context.Context, *applicationDirectory, string) ([]identity.Process, error) { return nil, nil }
	if waiting, err := d.startReconnecting(t.Context(), "editor", descriptor.Program); err != nil || !waiting {
		t.Fatalf("the start found no copy from before the restart: %v %v", waiting, err)
	}
	if reconnecting, err := d.chatReconnecting(t.Context(), "editor", "chat", time.Time{}); err != nil || reconnecting {
		t.Fatalf("the chat counts as reconnecting beside a copy found for a start: %v %v", reconnecting, err)
	}
	d.mu.RLock()
	changed := d.changed
	d.mu.RUnlock()
	close(ended)
	select {
	case <-changed:
	case <-time.After(time.Until(testWaitDeadline(t))):
		t.Fatal("the copy's exit did not wake the directory")
	}
	if waiting, err := d.startReconnecting(t.Context(), "editor", descriptor.Program); err != nil || waiting {
		t.Fatalf("the start still waits after the copy exited: %v %v", waiting, err)
	}
}
