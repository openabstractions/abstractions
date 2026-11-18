package main

import (
	"path/filepath"
	"testing"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The person's answering right for an OA tool at the removed folder holds at
// the moved tool, with no new question.
func TestInstallMoveCarriesAnsweringRight(t *testing.T) {
	machine, user, _ := movedInstall(t)
	r := testRights(t, t.TempDir())
	old := rwire.Subject{Account: r.owner, Program: filepath.Join(machine, "provider.exe")}
	moved := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "provider.exe")}
	if err := r.policy.RegisterAction(rights.MetaAnswerAction); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(old, rights.MetaAnswerAction, rights.MetaScopeApps, true); err != nil {
		t.Fatal(err)
	}
	removeInstall(t, machine)
	m, ok := (&runtimeProviders{installation: filepath.Join(user, installationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	var logged []string
	r.repairMovedInstall(t.Context(), m, func(err error) { logged = append(logged, err.Error()) })
	if got := r.policy.Decide(moved, rights.MetaAnswerAction, rights.MetaScopeApps).Outcome; got != rwire.DecisionOutcomePermitted {
		t.Fatalf("answering right not carried: %s %q", got, logged)
	}
}

// movedTypedFixture is a runtime whose credentials host defines a typed
// selection, with an OA tool installed in machine and in user.
func movedTypedFixture(t *testing.T) (r *runtimeRights, selection rwire.PermissionSelection, machine, user string) {
	machine, user, _ = movedInstall(t)
	r = testRights(t, t.TempDir())
	holder, err := credentials.Open(credentials.Config{Backend: &privateReleaseMemory{values: map[string][]byte{}}, Namespace: "install-move-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	c := &runtimeCredentials{runtimeRights: r, holder: holder, host: &credservice.Host{}}
	c.host.Authorization = credservice.AuthorizationConfig{Admit: c.admitScoped, Quiet: c.checkScoped, Legacy: c.checkLegacy}
	r.configure(&host.Options{Credentials: c.host, OnError: func(err error) { t.Error(err) }}, nil)
	if err := r.install(cwire.ResourceActions, nil); err != nil {
		t.Fatal(err)
	}
	target, err := credentials.PrepareCredentialTarget("install-move")
	if err != nil {
		t.Fatal(err)
	}
	selection, err = r.policy.Definitions.PrepareSelection(rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: credentials.ActionApply, ResourceProfile: credentials.ScopedUseResourceProfile}, Selector: rwire.ResourceSelector{Kind: rwire.ResourceSelectorKindOne, Target: target}})
	if err != nil {
		t.Fatal(err)
	}
	return r, selection, machine, user
}

// A typed Block on an OA tool at the removed folder holds at the moved tool.
func TestInstallMoveCarriesTypedBlock(t *testing.T) {
	ctx := t.Context()
	r, selection, machine, user := movedTypedFixture(t)
	old := rwire.Subject{Account: r.owner, Program: filepath.Join(machine, "provider.exe")}
	moved := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "provider.exe")}
	revision, _, err := r.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	block, err := r.policy.SetSelectorRuleContext(ctx, revision, rwire.SelectorRule{Subject: old, Selection: selection, Permit: false}, rights.RuleEdit{By: r.self(), Why: "person's block"}, func() error { return nil })
	if err != nil || block.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("fixture block: %s %v", block.Outcome, err)
	}
	removeInstall(t, machine)
	m, ok := (&runtimeProviders{installation: filepath.Join(user, installationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	var logged []string
	r.repairMovedInstall(ctx, m, func(err error) { logged = append(logged, err.Error()) })
	read := r.policy.ReadSelectorRuleContext(ctx, moved, selection)
	if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Rule.Permit {
		t.Fatalf("typed Block not carried: %+v %q", read, logged)
	}
	logged = nil
	r.repairMovedInstall(ctx, m, func(err error) { logged = append(logged, err.Error()) })
	if len(logged) != 0 {
		t.Fatalf("repeat carried again: %q", logged)
	}
}

// A typed permit the person removed after the move read the typed rules is
// not written at the moved tool.
func TestInstallMoveSkipsTypedPermitRemovedAfterSnapshot(t *testing.T) {
	ctx := t.Context()
	r, selection, machine, user := movedTypedFixture(t)
	old := rwire.Subject{Account: r.owner, Program: filepath.Join(machine, "provider.exe")}
	moved := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "provider.exe")}
	revision, _, err := r.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	allow, err := r.policy.SetSelectorRuleContext(ctx, revision, rwire.SelectorRule{Subject: old, Selection: selection, Permit: true}, rights.RuleEdit{By: r.self(), Why: "person's allow"}, func() error { return nil })
	if err != nil || allow.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("fixture allow: %s %v", allow.Outcome, err)
	}
	// The carry read this permit; the person removes it before the write.
	removed, err := r.policy.RemoveSelectorRuleContext(ctx, allow.Revision, old, selection, rights.RuleEdit{By: r.self(), Why: "person's removal"}, func() error { return nil })
	if err != nil || removed.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("fixture removal: %s %v", removed.Outcome, err)
	}
	removeInstall(t, machine)
	if written, err := r.setMovedSelector(ctx, old, moved, selection, true); err != nil || written {
		t.Fatalf("removed permit carried: %v %v", written, err)
	}
	if read := r.policy.ReadSelectorRuleContext(ctx, moved, selection); read.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("moved tool holds a typed rule: %+v", read)
	}
}
