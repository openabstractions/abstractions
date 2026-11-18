package main

import (
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Removing a registration frees the name only from the program that
// registration named. When another app holds the name, as after an
// operator registered a different program under it, the holder keeps it.
func TestRemovingAnotherProgramsRegistrationKeepsTheHoldersName(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	d.receiveReleased = f.a.rights.releaseReceiveName
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if err := policy.Set(f.lemonade, grants.ApplicationReceiveAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	if r := d.remove(ctx, f.panel, "notes"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:notes"); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("removing another program's registration freed the holder's name: %v", got.Outcome)
	}
}
