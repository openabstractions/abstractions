package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"path/filepath"
	"strings"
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
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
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
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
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

// A typed answer's Allow carried to the moved tool keeps its question ID
// and setter: Undo and Remove of the answer take it at both folders.
func TestInstallMoveTypedAllowFollowsItsAnswer(t *testing.T) {
	for _, way := range []string{"undo", "remove"} {
		t.Run(way, func(t *testing.T) {
			ctx := t.Context()
			r, selection, machine, user := movedTypedFixture(t)
			old := rwire.Subject{Account: r.owner, Program: filepath.Join(machine, "provider.exe")}
			moved := rwire.Subject{Account: r.owner, Program: filepath.Join(user, "provider.exe")}
			admit := func() error { return nil }
			effect, err := r.policy.Definitions.PreparePermissionEffect(old, []rwire.PermissionSelection{selection}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			id := strings.Repeat("c", 32)
			revision, _, err := r.policy.SelectorSnapshotContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if v, err := r.policy.ApplyPermissionEffect(ctx, revision, effect, rights.RuleEdit{By: r.self()}, id, []string{id}, admit); err != nil || v.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("answer: %+v %v", v, err)
			}
			removeInstall(t, machine)
			m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
			if !ok {
				t.Fatal("no repair rule")
			}
			var logged []string
			r.repairMovedInstall(ctx, m, func(err error) { logged = append(logged, err.Error()) })
			if read := r.policy.ReadSelectorRuleContext(ctx, moved, selection); read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || !read.Record.Rule.Permit || read.Record.SetBy != r.self() {
				t.Fatalf("typed Allow not carried with its setter: %+v %q", read, logged)
			}
			revision, _, err = r.policy.SelectorSnapshotContext(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var v rwire.SelectorEdit
			if way == "undo" {
				v, err = r.policy.UndoPermissionEffect(ctx, revision, effect, r.self(), id, admit)
			} else {
				v, err = r.policy.RemoveSelectorRuleContext(ctx, revision, old, effect.Selections[0], rights.RuleEdit{By: r.self()}, admit)
			}
			if err != nil || v.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("%s: %+v %v", way, v, err)
			}
			for _, s := range []rwire.Subject{old, moved} {
				if read := r.policy.ReadSelectorRuleContext(ctx, s, selection); read.Outcome != rwire.RuleReadOutcomeUnknown {
					t.Fatalf("%s left the permit at %s: %+v", way, s.Program, read)
				}
			}
		})
	}
}

// A typed Block and Allow the person set in one batch edit both stand at the
// moved tools after an install move.
func TestInstallMoveCarriesBatchEditedTypedRules(t *testing.T) {
	ctx := t.Context()
	r, selection, machine, user := movedTypedFixture(t)
	tool := func(dir, name string) rwire.Subject {
		return rwire.Subject{Account: r.owner, Program: filepath.Join(dir, name)}
	}
	revision, _, err := r.policy.SelectorSnapshotContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	edit := rwire.SelectorRulesEdit{ExpectedRevision: revision, Why: "person's edit", Set: []rwire.SelectorRule{
		{Subject: tool(machine, "provider.exe"), Selection: selection, Permit: true},
		{Subject: tool(machine, "picture.exe"), Selection: selection, Permit: false},
	}}
	if v, err := r.policy.EditSelectorRulesContext(ctx, edit, r.self(), func() error { return nil }); err != nil || v.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("batch edit: %+v %v", v, err)
	}
	removeInstall(t, machine)
	m, ok := (&runtimeProviders{installation: filepath.Join(user, oasetup.InstallationDeclarationsDir)}).installMove()
	if !ok {
		t.Fatal("no repair rule")
	}
	var logged []string
	r.repairMovedInstall(ctx, m, func(err error) { logged = append(logged, err.Error()) })
	for name, permit := range map[string]bool{"provider.exe": true, "picture.exe": false} {
		read := r.policy.ReadSelectorRuleContext(ctx, tool(user, name), selection)
		if read.Outcome != rwire.RuleReadOutcomeFound || read.Record == nil || read.Record.Rule.Permit != permit {
			t.Fatalf("%s not carried: %+v %q", name, read, logged)
		}
	}
}
