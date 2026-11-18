//go:build windows

package main

import (
	"context"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// A read waiting for a starting source follows the supervisor that holds
// its name in the providers' own table. A replacement that can start keeps
// it waiting; one whose program is missing ends the wait, and the read
// takes what a new read would: no ready source.
func TestAWaitingInventoryReadFollowsItsNameAndStopsForAReplacementThatCannotStart(t *testing.T) {
	const name = "fixture-inventory"
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, timing: defaultProviderTiming,
		decide: func(context.Context, string, string, string) bool { return true }}
	supervisor := func(readiness wire.DeclarationReadiness) *providerSupervisor {
		return &providerSupervisor{p: p, stop: make(chan struct{}), readiness: readiness, accepted: []string{"store:fixture"},
			file: providerFile{Declaration: providerDeclaration{Name: name, Program: `C:\fixture\provider.exe`, Transport: transportNative,
				Activation: wire.ActivationOnDemand.String(), Contracts: []string{storageInventorySource}, Resources: []string{"store:fixture"}}}}
	}
	changed := func() {
		p.mu.Lock()
		close(p.inventoryChanges)
		p.inventoryChanges = make(chan struct{})
		p.mu.Unlock()
	}
	type resolved struct {
		present bool
		err     error
	}
	// wait starts a read of the source while it starts, and replaces it in
	// the table with each of then, one change after another.
	wait := func(then ...*providerSupervisor) resolved {
		t.Helper()
		p.mu.Lock()
		p.supervisors[name] = supervisor(wire.DeclarationReadinessStarting)
		p.mu.Unlock()
		p.inventoryGeneration()
		source, ok := p.supervisors[name].pendingInventorySource(t.Context())
		if !ok || !slices.Equal(source.Stores, []string{"fixture"}) {
			t.Fatalf("pending source %+v %v", source, ok)
		}
		answer := make(chan resolved, 1)
		go func() {
			_, present, err := source.Reader.(*startingInventoryReader).resolve()
			answer <- resolved{present, err}
		}()
		for _, next := range then {
			p.mu.Lock()
			p.supervisors[name] = next
			p.mu.Unlock()
			changed()
		}
		return <-answer
	}

	// A replacement that is idle and can start keeps the read waiting until
	// it is ready.
	if got := wait(supervisor(wire.DeclarationReadinessIdle), supervisor(wire.DeclarationReadinessReady)); got.err != nil || !got.present {
		t.Fatalf("read across a replacement that starts: %+v", got)
	}
	// A replacement whose program is missing, or whose predecessor did not
	// halt, ends the wait with no ready source.
	missing := supervisor(wire.DeclarationReadinessIdle)
	missing.missing = true
	blocked := supervisor(wire.DeclarationReadinessIdle)
	blocked.haltBlocked.Store(true)
	for _, next := range []*providerSupervisor{missing, blocked} {
		if got := wait(next); got.err != nil || got.present {
			t.Fatalf("read after a replacement that cannot start: %+v", got)
		}
	}
}
