package main

import (
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A read of the registrations while the start adopts host permissions waits
// for the adoption and then answers the registrations; it never reads
// unavailable for it.
func TestARegistrationReadDuringTheStartsAdoptionWaitsForIt(t *testing.T) {
	run := newRemovalRun(t)
	if out := run.register("comfyui", "ComfyUI"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("register: %+v", out)
	}
	b := &runtimeHostBindings{}
	b.current.Store(&hostBindingPublication{adopting: true})
	waiting := make(chan struct{})
	signal := func() { close(waiting) }
	b.adoptionWaits.Store(&signal)
	run.d.hostBindingOwner.Store(&runtimeProviders{hostBindings: b})
	answer := make(chan wire.ApplicationOutcome, 1)
	go func() {
		_, _, _, out := run.d.applicationV3Snapshot(t.Context(), run.panel, "")
		answer <- out
	}()
	select {
	case out := <-answer:
		t.Fatalf("the read during the adoption answered %s", out)
	case <-waiting:
	}
	b.adoptionWaits.Store(nil)
	b.current.Store(&hostBindingPublication{adopted: true})
	b.signalState()
	if out := <-answer; out != wire.ApplicationOutcomePage {
		t.Fatalf("the read after the adoption: %s", out)
	}
}
