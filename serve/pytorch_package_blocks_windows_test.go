//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// splitOff moves the facet name of 0.9.0's record to a second gone
// program in the same tools folder, with the same image record, as a PC
// whose two names came from two programs. It returns that program's key.
func (f *pyTorchTakeover) splitOff(t *testing.T, name string) string {
	t.Helper()
	y := filepath.Join(filepath.Dir(f.old), "later", "pytorchd.exe")
	ref := registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}
	out := f.run.d.editProgramRegistration(t.Context(), func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		record, ok := s.programRecord(f.old)
		if !ok {
			return registration.Change{Outcome: registration.OutcomeConflict}, nil
		}
		spec, err := s.programSpec(t.Context(), f.old, entries)
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		other := registrationWithoutFacet(spec, ref)
		mine := spec
		mine.Program = y
		mine.Providers = nil
		for _, p := range spec.Providers {
			if p.Name == name {
				mine.Providers = append(mine.Providers, p)
			}
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		moved := record
		moved.Key, moved.Revision = y, revision
		if record.Revision, err = applicationToken(); err != nil {
			return registration.Change{}, err
		}
		s.keepProgramShape(f.old, record, other)
		s.keepProgramShape(y, moved, mine)
		source := s.programSources[f.old]
		source.Program = y
		s.programSources[y] = source
		s.programDeclarers[y] = s.programDeclarers[f.old]
		if v, ok := s.programFacetSources[f.old][ref]; ok {
			s.programFacetSources[y] = withFacetKey(nil, ref, v)
		}
		if v, ok := s.programFacetDigests[f.old][ref]; ok {
			s.programFacetDigests[y] = withFacetKey(nil, ref, v)
		}
		if v, ok := s.programFacetConditions[f.old][ref]; ok {
			s.programFacetConditions[y] = withFacetKey(nil, ref, v)
		}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	})
	if out.Outcome != registration.OutcomeApplied {
		t.Fatalf("split: %+v", out)
	}
	if row, ok := programRegistrationNow(f.run.d, y); !ok || len(row.Spec.Providers) != 1 {
		t.Fatalf("the second program does not hold %s: %+v %v", name, row, ok)
	}
	return y
}

// declareWithOwn rewrites the package root's declaration with a name of
// the package's own, which no earlier program holds, and the names keep.
func (f *pyTorchTakeover) declareWithOwn(t *testing.T, keep ...string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(pytorchPackageSource(t), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	var providers []any
	for _, provider := range d["providers"].([]any) {
		p := provider.(map[string]any)
		if p["name"] == "pytorch-image" {
			own := maps.Clone(p)
			own["name"], own["endpoint"] = "pytorch-own", "pytorch-own"
			providers = append(providers, own)
		}
		for _, name := range keep {
			if p["name"] == name {
				providers = append(providers, p)
			}
		}
	}
	d["providers"] = providers
	out, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, packageDeclarationFile), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// rulesFollow sets on old a permit and a Block of the person's, and a
// Block of another app on old's path, and returns the check that after the
// takeover all three stand at the package's program.
func (f *pyTorchTakeover) rulesFollow(t *testing.T, old string) func(t *testing.T) {
	t.Helper()
	policy := f.run.f.a.rights.policy
	const use, block = "example.service/use", "example.service/block"
	for _, action := range []string{use, block} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	subject := func(program string) rwire.Subject {
		return rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	app := subject(filepath.Join(t.TempDir(), "other-app.exe"))
	if err := policy.Set(subject(old), use, "*", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(subject(old), block, "*", false); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(app, use, "program:"+identity.NormalizeSubjectProgram(old), false); err != nil {
		t.Fatal(err)
	}
	return func(t *testing.T) {
		t.Helper()
		next := subject(f.program)
		if r := policy.ReadRule(next, block, "*"); r.Record == nil || r.Record.Rule.Permit {
			t.Fatalf("the person's Block on %s did not reach the package's program: %+v", old, r)
		}
		if r := policy.ReadRule(next, use, "*"); r.Record == nil || !r.Record.Rule.Permit {
			t.Fatalf("the person's permit on %s did not reach the package's program: %+v", old, r)
		}
		if r := policy.ReadRule(app, use, "program:"+next.Program); r.Record == nil || r.Record.Rule.Permit {
			t.Fatalf("another app's Block on %s did not follow to the package's path: %+v", old, r)
		}
	}
}

// A package program that registered a name of its own first, then takes
// 0.9.0's pytorchd over: no earlier pass moved the old program's rules, so
// the person's permit and Block and another app's Block on its path all
// stand at the package's program.
func TestPackageWithItsOwnNameTakesTheOldProgramsRules(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	f.declareWithOwn(t)
	if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := programRegistrationNow(f.run.d, identity.NormalizeSubjectProgram(f.program)); !ok {
		t.Fatal("the package's own name did not register")
	}
	check := f.rulesFollow(t, f.old)
	f.declareWithOwn(t, "pytorch-image", "pytorch")
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take 0.9.0's pytorchd over")
	}
	check(t)
}

// The two names come from two programs in two passes: the second
// program's rules all move to the package's program, since no earlier pass
// moved them.
func TestPackageTakesTheSecondOldProgramsRules(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	y := f.splitOff(t, "pytorch")
	check := f.rulesFollow(t, y)
	f.declareOnly(t, "pytorch-image")
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the first name did not move")
	}
	f.declareBoth(t)
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the second name did not move")
	}
	if _, ok := programRegistrationNow(f.run.d, y); ok {
		t.Fatal("the second program keeps its registration")
	}
	check(t)
}

// The first pass cannot write rights, so nothing moves; the package's
// program then registers a name of its own. The next pass finds no record
// that this old program's rules moved and moves them all: the person's
// permit and Block both stand at the package's program.
func TestPackageMovesEveryRuleAfterAFailedFirstPass(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	policy := f.run.f.a.rights.policy
	const use, block = "example.service/use", "example.service/block"
	for _, action := range []string{use, block} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	subject := func(program string) rwire.Subject {
		return rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	if err := policy.Set(subject(f.old), use, "*", true); err != nil {
		t.Fatal(err)
	}
	if err := policy.Set(subject(f.old), block, "*", false); err != nil {
		t.Fatal(err)
	}
	moves := f.p.takeoverRules
	f.p.takeoverRules = func(context.Context, string, string, bool) error { return errors.New("rights are not running yet") }
	if f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("a registration moved without its rules")
	}
	f.declareWithOwn(t)
	if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, true); err != nil {
		t.Fatal(err)
	}
	if _, ok := programRegistrationNow(f.run.d, identity.NormalizeSubjectProgram(f.program)); !ok {
		t.Fatal("the package's own name did not register")
	}
	f.p.takeoverRules = moves
	f.declareWithOwn(t, "pytorch-image", "pytorch")
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take 0.9.0's pytorchd over")
	}
	if r := policy.ReadRule(subject(f.program), use, "*"); r.Record == nil || !r.Record.Rule.Permit {
		t.Fatalf("the person's 0.9.0 permit stayed behind: %+v", r)
	}
	if r := policy.ReadRule(subject(f.program), block, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the person's 0.9.0 Block stayed behind: %+v", r)
	}
	if !f.run.d.programRulesTaken(t.Context(), identity.NormalizeSubjectProgram(f.program), f.old) {
		t.Fatal("the registration does not record the move of the old program's rules")
	}
	f.run.start(t)
	if !f.run.d.programRulesTaken(t.Context(), identity.NormalizeSubjectProgram(f.program), f.old) {
		t.Fatal("a second start does not read the record of the moved rules")
	}
}

// After a first pass that moved the rules, the person permits on the
// package's program what the old program blocked. The pass that brings the
// second name copies the old program's Block and keeps the person's later
// permit.
func TestPersonsPermitOverACopiedBlockStands(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	policy := f.run.f.a.rights.policy
	const block = "example.service/block"
	if err := policy.RegisterAction(block); err != nil {
		t.Fatal(err)
	}
	subject := func(program string) rwire.Subject {
		return rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	if err := policy.Set(subject(f.old), block, "*", false); err != nil {
		t.Fatal(err)
	}
	f.declareOnly(t, "pytorch-image")
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the first name did not move")
	}
	if r := policy.ReadRule(subject(f.program), block, "*"); r.Record == nil || r.Record.Rule.Permit {
		t.Fatalf("the first pass did not copy the Block: %+v", r)
	}
	snapshot, err := policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(filepath.Dir(f.old), "panel.exe"))}
	if edit, err := policy.ChangeRule(snapshot.Revision, subject(f.program), block, "*", personRuleEdit(panel, true), func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the person's permit: %+v %v", edit, err)
	}
	f.declareBoth(t)
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the second name did not move")
	}
	if r := policy.ReadRule(subject(f.program), block, "*"); r.Record == nil || !r.Record.Rule.Permit {
		t.Fatalf("the person's later permit gave way to the old program's Block: %+v", r)
	}
}

// The first pass cannot write rights; the package's program registers a
// name of its own, and the person refuses one target on it. The next pass
// moves every rule of the old program, and that target stays refused.
func TestPersonsDenyOnThePackageProgramStandsTheFirstMove(t *testing.T) {
	f := newPyTorchTakeover(t, pyTorchTakeoverCase{})
	policy := f.run.f.a.rights.policy
	const use, other, block = "example.service/use", "example.service/other", "example.service/block"
	for _, action := range []string{use, other, block} {
		if err := policy.RegisterAction(action); err != nil {
			t.Fatal(err)
		}
	}
	subject := func(program string) rwire.Subject {
		return rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(program)}
	}
	for _, r := range []struct {
		action string
		permit bool
	}{{use, true}, {other, true}, {block, false}} {
		if err := policy.Set(subject(f.old), r.action, "*", r.permit); err != nil {
			t.Fatal(err)
		}
	}
	moves := f.p.takeoverRules
	f.p.takeoverRules = func(context.Context, string, string, bool) error { return errors.New("rights are not running yet") }
	if f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("a registration moved without its rules")
	}
	f.declareWithOwn(t)
	if err := f.p.discoverProviderRegistrations(t.Context(), f.run.d, true); err != nil {
		t.Fatal(err)
	}
	snapshot, err := policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: f.run.f.a.rights.owner, Program: identity.NormalizeSubjectProgram(filepath.Join(filepath.Dir(f.old), "panel.exe"))}
	if edit, err := policy.ChangeRule(snapshot.Revision, subject(f.program), use, "*", personRuleEdit(panel, false), func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the person's refusal: %+v %v", edit, err)
	}
	f.p.takeoverRules = moves
	f.declareWithOwn(t, "pytorch-image", "pytorch")
	if !f.p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take 0.9.0's pytorchd over")
	}
	want := map[string]bool{use: false, other: true, block: false}
	for action, permit := range want {
		if r := policy.ReadRule(subject(f.program), action, "*"); r.Record == nil || r.Record.Rule.Permit != permit {
			t.Fatalf("%s at the package's program is %+v, want permit=%v", action, r, permit)
		}
	}
}
