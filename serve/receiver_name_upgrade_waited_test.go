package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The upgrade pass carries over the names of receivers the person kept. An
// entry an earlier version left waiting for the person's Keep is registered
// at the upgrade start and gets no name: its next registration asks.
func TestUpgradeGivesNoNameToAnEntryThatWaitedForKeep(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	f := run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	if err := policy.RegisterAction(grants.ApplicationReceiveAction); err != nil {
		t.Fatal(err)
	}
	kept := wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}
	if r := run.d.register(run.ctx, f.comfy, kept); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	waited := wire.ApplicationDescriptor{Name: "codex", Program: f.lemonade.Program, Title: "Codex", StartGuidance: "Open"}
	if r := run.d.register(run.ctx, f.lemonade, waited); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	// An earlier version's mark: codex waits for the person's Keep.
	marks, err := json.Marshal(map[string]selfMark{"codex": {Question: "earlier-keep", Program: f.lemonade.Program}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run.d.dir, selfRegisteredFile), marks, 0o600); err != nil {
		t.Fatal(err)
	}
	run.start(t)
	if !run.d.waitedAtOpen["codex"] {
		t.Fatal("the start did not register the waiting entry")
	}
	if err := run.d.upgradeReceiverGrants(run.ctx, f.a.rights.permitReceiverOnUpgrade); err != nil {
		t.Fatal(err)
	}
	if got := policy.ReadRule(f.comfy, grants.ApplicationReceiveAction, "app:notes"); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the kept receiver lost its name: %v", got.Outcome)
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationReceiveAction, "app:codex"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("an entry the person never kept was given its name")
	}
}
