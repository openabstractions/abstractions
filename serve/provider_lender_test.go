package main

import (
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// lenderHeldFor is how long a held launch is watched for a wrong start, and
// lenderSettleWithin how long a released one may take: the wait returns
// within a millisecond of the lender's change here.
const (
	lenderHeldFor      = 50 * time.Millisecond
	lenderSettleWithin = 5 * time.Second
)

// Ruling BB section 5: the model host's launch waits by event while
// residencyd, which its serve line names, is starting, and goes ahead once
// residencyd reads ready, or settles any other way, so a load never takes
// the file path because the lender was not up yet.
func TestAModelHostLaunchWaitsWhileItsLenderStarts(t *testing.T) {
	p := &runtimeProviders{changes: make(chan struct{}), supervisors: map[string]*providerSupervisor{}}
	supervisor := func(d providerDeclaration) *providerSupervisor {
		s := &providerSupervisor{p: p, file: providerFile{Declaration: d}, readiness: wire.DeclarationReadinessIdle,
			wanted: make(chan struct{}), stop: make(chan struct{}), done: make(chan struct{}), retry: make(chan struct{}, 1)}
		p.supervisors[d.Name] = s
		return s
	}
	lender := supervisor(providerDeclaration{Name: residencyName, Endpoint: residencyEndpoint, Contracts: []string{storageLoan},
		Activation: wire.ActivationOnDemand.String()})
	host := supervisor(providerDeclaration{Name: modelHostName, Endpoint: modelHostName,
		Arguments: []string{"serve", argResidency, residencyEndpoint}, Activation: wire.ActivationOnDemand.String()})
	launched := func() chan bool {
		done := make(chan bool, 1)
		go func() { done <- host.awaitLender() }()
		return done
	}
	held := func(done chan bool, why string) {
		t.Helper()
		select {
		case <-done:
			t.Fatalf("the model host launched while residencyd was %s", why)
		case <-time.After(lenderHeldFor):
		}
	}
	settled := func(done chan bool, why string) {
		t.Helper()
		select {
		case ok := <-done:
			if !ok {
				t.Fatalf("the wait for residencyd %s ended as stopped", why)
			}
		case <-time.After(lenderSettleWithin):
			t.Fatalf("the model host still waits after residencyd %s", why)
		}
	}

	// A lender the runtime has not started holds nothing back.
	settled(launched(), "was never started")

	lender.mu.Lock()
	lender.started = true
	lender.mu.Unlock()
	done := launched()
	held(done, "idle before its launch")
	lender.set(wire.DeclarationReadinessStarting, "launched")
	held(done, "starting")
	lender.set(wire.DeclarationReadinessReady, "")
	settled(done, "read ready")

	// A lender that exits while starting lets the model host launch on the
	// file path.
	lender.set(wire.DeclarationReadinessStarting, "launched")
	done = launched()
	held(done, "starting again")
	lender.set(wire.DeclarationReadinessRestarting, "exited")
	settled(done, "exited")

	// Supervision stopping ends the wait.
	lender.set(wire.DeclarationReadinessStarting, "launched")
	done = launched()
	close(host.stop)
	select {
	case ok := <-done:
		if ok {
			t.Fatal("a stopped supervisor launched")
		}
	case <-time.After(lenderSettleWithin):
		t.Fatal("a stopped supervisor still waits")
	}

	// A provider whose serve line names no lender never waits.
	plain := supervisor(providerDeclaration{Name: "other", Endpoint: "other", Activation: wire.ActivationOnDemand.String()})
	if !plain.awaitLender() {
		t.Fatal("a provider with no lender was held")
	}
}
