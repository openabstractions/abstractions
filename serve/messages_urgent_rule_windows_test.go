//go:build windows

package main

import (
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestUrgentRuleIsSetOnlyByThePanelAndEndsWithTheReceiver: a manifest that
// asks for application.message_interrupt gets no question line and no
// Connect rule, at a first Connect and at an update, which both read
// connectLegacyRequest; and the person's rule for a receiver goes when that
// receiver is removed, so installing it again finds the switch off.
func TestUrgentRuleIsSetOnlyByThePanelAndEndsWithTheReceiver(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	request := registration.RequestedPermission{Action: grants.ApplicationMessageInterruptAction, Resource: registration.Raw(`"app:notes"`)}
	if _, ok := connectLegacyRequest(catalog, "sender", request, grants.TierFacts{}); ok {
		t.Fatal("Connect writes a manifest's interrupt request")
	}
	if lines := questionGrants(catalog, "sender", []registration.RequestedPermission{request}, grants.TierFacts{}, func(s string) string { return s }); len(lines) != 0 {
		t.Fatal("the Connect question lists the interrupt request", lines)
	}

	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	policy.Definitions = catalog
	for _, action := range []string{grants.ApplicationReceiveAction, grants.ApplicationMessageInterruptAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	d.receiveReleased = f.a.rights.releaseReceiveName
	notes := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, notes); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	sender := rwire.Subject{Account: f.comfy.Account, Program: f.panel.Program}
	if err := policy.Set(sender, grants.ApplicationMessageInterruptAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	if r := d.remove(ctx, f.panel, "notes"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if r := d.register(ctx, f.comfy, notes); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if got := policy.ReadRule(sender, grants.ApplicationMessageInterruptAction, "app:notes"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the urgent switch stayed on after the receiver was removed and installed again")
	}
}
