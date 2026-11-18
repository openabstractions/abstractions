package main

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A person's removal waits for a running installation pass only until its
// caller's deadline, and then says why.
func TestRemovalWaitsForAnInstallationPassOnlyUntilItsCallerEnds(t *testing.T) {
	p := &runtimeProviders{}
	if !p.adoptMu.lock(t.Context()) {
		t.Fatal("the pass could not take the lock")
	}
	defer p.adoptMu.Unlock()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	change := p.removeStore(ctx, "", "modelhost", nil, nil)
	if change.Outcome != wire.DeclarationEditOutcomeUnavailable || change.Reason != "installation_pass" {
		t.Fatalf("removal under a running pass: %+v", change)
	}
}
