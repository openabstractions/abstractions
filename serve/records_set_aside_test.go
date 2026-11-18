package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// setAsideFile answers the bytes of name in the one set-aside item under
// folder that holds it.
func setAsideFile(t *testing.T, folder, name string) ([]byte, setAsideMeta) {
	t.Helper()
	items, metas := setAsideItems(folder)
	for i, item := range items {
		if b, err := os.ReadFile(filepath.Join(item, name)); err == nil {
			return b, metas[i]
		}
	}
	t.Fatalf("no set-aside item in %s holds %s (items %v)", folder, name, items)
	return nil, setAsideMeta{}
}

// An entry the person disabled keeps its name while its record is set
// aside: neither a new applications@3 entry nor an applications@2
// descriptor takes it, so whatever is keyed to the name stays the
// person's decision.
func TestASetAsideDisabledEntryKeepsItsName(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	r := registration1459Publish(t, d, "native", registration1459Program("native.exe"), "Native", "operator", "")
	if out := d.changeApplicationV3(ctx, rights.Subject{Account: "account", Program: "operator"}, "native", r, "disabled"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatal(out)
	}
	if err := os.WriteFile(d.v3.filePath(d.v3.entries["native"].FileRevision), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, kept := d.v3.entries["native"]; kept || !d.v3.holds.names["native"] {
		t.Fatalf("entries %v holds %v", d.v3.entries, d.v3.holds)
	}
	v, f := registration1459File(t, "native", registration1459Program("other.exe"), "Other")
	if out := d.publishApplicationV3(ctx, v, f, "operator", ""); out.Outcome == wire.ApplicationOutcomeApplied {
		t.Fatal("a new entry took a set-aside disabled entry's name", out)
	}
	if out, created := d.addDescriptorPinned(ctx, v, nil, nil); out.Outcome != wire.ApplicationOutcomeConflict || created {
		t.Fatal("a descriptor took a set-aside disabled entry's name", out)
	}
	// A reopened directory reads the hold from the set-aside folder.
	reopened := registration1459Directory(t, filepath.Dir(d.dir))
	if !reopened.v3.holds.names["native"] {
		t.Fatal("the hold did not survive a restart", reopened.v3.holds)
	}
}

// A program a set-aside record keeps is not created again while it is set
// aside, unless the new record waits for the person's Keep; its installation
// declarations stay off, and every one no current record covers stays off
// while a removal receipt or an index is set aside.
func TestSetAsideProgramHoldsKeepItsPlaceAndItsDeclarationsOff(t *testing.T) {
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	candidate := registry3Candidate(t, "fixture")
	key := identity.NormalizeSubjectProgram(candidate.Key)
	d.v3.holds = registryHolds{names: map[string]bool{}, programs: map[string]bool{key: true}}
	if out := d.publishProgramRegistration(ctx, "", true, candidate, nil, "operator"); out.Outcome != registration.OutcomeConflict || out.Reason != "set_aside" {
		t.Fatal("a held program was created enabled", out)
	}
	if !d.registrationImportHeld(ctx, candidate.Key) {
		t.Fatal("the held program's declarations would be imported")
	}
	d.v3.holds = registryHolds{names: map[string]bool{}, programs: map[string]bool{}}
	if out := d.publishProgramRegistration(ctx, "", true, candidate, nil, "operator"); out.Outcome != registration.OutcomeApplied {
		t.Fatal(out)
	}
	// A current record of the program, such as one projected from an
	// applications@3 entry alone, does not release the import hold: the
	// import would merge the declarations into it with their old state.
	d.v3.holds = registryHolds{names: map[string]bool{}, programs: map[string]bool{key: true}}
	if !d.registrationImportHeld(ctx, candidate.Key) {
		t.Fatal("a current record released a set-aside record's import hold")
	}

	held := registrationProviderFiles(registry3Candidate(t, "held"))
	free := registrationProviderFiles(registry3Candidate(t, "free"))
	live := registrationProviderFiles(registry3Candidate(t, "live"))
	heldKey, _, err := legacyRegistrationSpec(held[0])
	if err != nil {
		t.Fatal(err)
	}
	files := append(append(append([]providerFile{}, held...), free...), live...)
	holdSetAsideDeclarations(files, live, registryHolds{programs: map[string]bool{identity.NormalizeSubjectProgram(heldKey): true}})
	for i, f := range files {
		if want := i < len(held); f.Disabled != want {
			t.Fatalf("%s disabled %v, want %v", f.Declaration.Name, f.Disabled, want)
		}
	}
	files = append(append(append([]providerFile{}, held...), free...), live...)
	holdSetAsideDeclarations(files, live, registryHolds{imports: true})
	for i, f := range files {
		if want := i < len(held)+len(free); f.Disabled != want {
			t.Fatalf("with imports held, %s disabled %v, want %v", f.Declaration.Name, f.Disabled, want)
		}
	}
}
