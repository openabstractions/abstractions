package main

import (
	identity "github.com/openabstractions/abstraction-identity"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// A receiver a 0.9.0 runtime registered keeps its name across the upgrade:
// the first 0.9.1 start writes its permit with reason upgrade and asks
// nothing, the app then registers again with no question, and a person's
// later Remove is not undone by the next start.
func TestReceiverRegisteredBeforeTheUpgradeKeepsItsName(t *testing.T) {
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
	// A 0.9.0 registration: no receiver grant existed yet.
	notes := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}
	if r := d.register(ctx, f.comfy, notes); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if err := d.upgradeReceiverGrants(ctx, f.a.rights.permitReceiverOnUpgrade); err != nil {
		t.Fatal(err)
	}
	rule := policy.ReadRule(f.comfy, grants.ApplicationReceiveAction, "app:notes")
	if rule.Outcome != rwire.RuleReadOutcomeFound || rule.Record == nil || !rule.Record.Rule.Permit || rule.Record.Why != receiveUpgradeWhy {
		t.Fatalf("the upgrade permit: %+v", rule)
	}
	d.receiveGrant = f.a.rights.receiveGrant
	f.a.rights.firstUse = f.a.admitFirstUse
	if refusal := f.a.rights.receiveGrant(ctx, f.comfy, nil, "notes", identity.Code{}, identity.ProofUnsigned); refusal != "" {
		t.Fatal("the upgraded receiver was refused its name")
	}
	if q := receiveQuestions(run, f.comfy.Program, "notes"); len(q) != 0 {
		t.Fatalf("the upgraded receiver was asked: %v", q)
	}
	if _, err := os.Stat(filepath.Join(d.dir, receiveUpgradeFile)); err != nil {
		t.Fatal("the pass left no mark", err)
	}
	if err := policy.Revoke(f.comfy, grants.ApplicationReceiveAction, "app:notes"); err != nil {
		t.Fatal(err)
	}
	if err := d.upgradeReceiverGrants(ctx, f.a.rights.permitReceiverOnUpgrade); err != nil {
		t.Fatal(err)
	}
	if again := policy.ReadRule(f.comfy, grants.ApplicationReceiveAction, "app:notes"); again.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the next start undid the person's Remove")
	}
}
