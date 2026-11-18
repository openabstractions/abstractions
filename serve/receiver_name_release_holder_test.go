package main

import (
	"errors"
	"path/filepath"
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

// Removing a sender app removes every full-tools rule naming it, for all its
// chats and for one, and keeps the rules naming other senders.
func TestSenderRemovalRemovesItsFullToolsRules(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	for _, action := range []string{grants.ApplicationReceiveAction, grants.ApplicationMessageFullToolsAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	d.receiveReleased = f.a.rights.releaseReceiveName
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	gone := []string{"app:notes", grants.MessageFullToolsChatResource("notes", "chat-1")}
	kept := grants.MessageFullToolsChatResource("other", "chat-1")
	for _, resource := range append(gone, kept) {
		if err := policy.Set(f.lemonade, grants.ApplicationMessageFullToolsAction, resource, true); err != nil {
			t.Fatal(err)
		}
	}
	if r := d.remove(ctx, f.panel, "notes"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	for _, resource := range gone {
		if got := policy.ReadRule(f.lemonade, grants.ApplicationMessageFullToolsAction, resource); got.Outcome == rwire.RuleReadOutcomeFound {
			t.Fatal("the removed sender's rule stayed", resource)
		}
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationMessageFullToolsAction, kept); got.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatal("another sender's rule went")
	}
}

// A removal whose revoke fails stays listed, also across a restart, and the
// rule counts for nothing until a later try removes it.
func TestFailedFullToolsRemovalIsTriedAgainAndCountsForNothing(t *testing.T) {
	run := newSelfRegisteredRunWith(t, true)
	ctx, d, f := run.ctx, run.d, run.f
	policy := f.a.rights.policy
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	policy.Definitions = catalog
	for _, action := range []string{grants.ApplicationReceiveAction, grants.ApplicationMessageFullToolsAction} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	record := filepath.Join(t.TempDir(), "full-tools-removals.json")
	f.a.rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: record}}
	d.receiveReleased = f.a.rights.releaseReceiveName
	if r := d.register(ctx, f.comfy, wire.ApplicationDescriptor{Name: "notes", Program: f.comfy.Program, Title: "Notes", StartGuidance: "Open"}); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if err := policy.Set(f.lemonade, grants.ApplicationMessageFullToolsAction, "app:notes", true); err != nil {
		t.Fatal(err)
	}
	saved := revokeFullToolsRule
	revokeFullToolsRule = func(*runtimeRights, rwire.Subject, string, string) error { return errors.New("revoke failed") }
	t.Cleanup(func() { revokeFullToolsRule = saved })
	if r := d.remove(ctx, f.panel, "notes"); r.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(r)
	}
	if !f.a.rights.fullToolsRemovalPending("notes") {
		t.Fatal("a failed removal left the list")
	}
	// A restart reads the list again and tries once more.
	revokeFullToolsRule = saved
	f.a.rights.fullTools = &fullToolsRemovals{record: &appliedEffects{path: record}}
	f.a.rights.fullTools.load()
	if !f.a.rights.fullToolsRemovalPending("notes") {
		t.Fatal("the restart forgot the pending removal")
	}
	f.a.rights.retryFullToolsRemovals()
	if f.a.rights.fullToolsRemovalPending("notes") {
		t.Fatal("the retried removal stayed listed")
	}
	if got := policy.ReadRule(f.lemonade, grants.ApplicationMessageFullToolsAction, "app:notes"); got.Outcome == rwire.RuleReadOutcomeFound {
		t.Fatal("the removed sender's rule stayed after the retry")
	}
}
