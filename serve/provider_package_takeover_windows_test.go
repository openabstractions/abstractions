//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
)

// takeoverFixture is a kept model host whose program then leaves the tools
// folder, and an engine package beside it that declares modelhost with the
// kept facet. It returns the package's program.
func takeoverFixture(t *testing.T) (*keptModelHost, string) {
	t.Helper()
	k := newKeptModelHost(t)
	p := k.registry.providers
	tools := filepath.Dir(k.program)
	if err := os.MkdirAll(filepath.Join(tools, oasetup.InstallationDeclarationsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	p.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	withoutComponentRows(t, "modelhostd", "pytorchd")
	_, facet := k.facet(t)
	root := filepath.Join(tools, enginePackagesDir, "llamacpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "llamacpp-provider.exe")
	copyProgram(t, k.program, program)
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, program) }
	savedCheck := integrationMachineCheck
	t.Cleanup(func() { integrationMachineCheck = savedCheck })
	integrationMachineCheck = func(string) error { return nil }
	p.takeoverRules = k.run.f.a.rights.movePackageRules
	p.takeoverBlocks = k.run.f.a.rights.movePackageBlocks
	spec := registration.RegistrationSpec{Program: "llamacpp-provider.exe", Providers: []registration.ProviderFacet{facet}}
	raw, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Our llama.cpp package's manifest: one required part that reads GGUF.
	manifest, err := os.ReadFile(filepath.Join("..", "adopters", "llamacpp", "manifest", enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(k.program); err != nil {
		t.Fatal(err)
	}
	return k, program
}

// A kept model host whose program the update removed is taken over by the
// package that declares modelhost: the Keep, the generation and the
// model_context designation follow the name, with no question. A second
// pass and the adoption that follows change nothing.
func TestPackageTakesOverAKeptModelHost(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	before, _ := k.facet(t)
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	next := identity.NormalizeSubjectProgram(program)
	moved, ok := programRegistrationNow(k.run.d, next)
	if !ok {
		t.Fatal("no registration at the package's program")
	}
	if _, ok := programRegistrationNow(k.run.d, k.key); ok {
		t.Fatal("the gone program keeps its registration")
	}
	check := func(when string) {
		t.Helper()
		row, ok := programRegistrationNow(k.run.d, next)
		if !ok || row.State != registration.StateEnabled || row.Epoch != before.Epoch {
			t.Fatalf("%s: the taken-over registration is off or has a new generation: %+v (kept %s)", when, row, before.Epoch)
		}
		if !k.run.d.lock(t.Context()) {
			t.Fatal("directory lock")
		}
		approval := k.run.d.v3.programApprovals[next]
		k.run.d.unlock()
		if approval.Pending || approval.KeptGeneration != row.Epoch {
			t.Fatalf("%s: the Keep did not follow the name: %+v", when, approval)
		}
		if len(row.Spec.Providers) != 1 || !slices.Equal(row.Spec.Providers[0].ConfigKeys, hostdeclaration.ChatConfigKeys()) {
			t.Fatalf("%s: the config keys did not follow: %+v", when, row.Spec.Providers)
		}
		rows, err := k.run.d.providerConfigCandidates(t.Context(), program, "model_context")
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: the package's program is not designated for model_context: %+v %v", when, rows, err)
		}
	}
	check("takeover")
	if p.takePackageNamesOver(t.Context()) {
		t.Fatal("a second takeover changed the registry")
	}
	if err := p.discoverProviderRegistrations(t.Context(), k.run.d, false); err != nil {
		t.Fatal(err)
	}
	check("adoption")
	if after, _ := programRegistrationNow(k.run.d, next); after.Revision != moved.Revision {
		t.Fatalf("adoption rewrote the taken-over registration: %s then %s", moved.Revision, after.Revision)
	}
}

// The person's Turn off stands through the takeover.
func TestPackageTakeoverKeepsTheTurnOff(t *testing.T) {
	k, program := takeoverFixture(t)
	before, _ := k.facet(t)
	disabled := false
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: modelHostName}
	if off := k.registry.changeProgramAdmitted(t.Context(), k.caller, before.Revision, facet, &disabled, nil); off.Outcome != registration.OutcomeApplied {
		t.Fatalf("turn off: %+v", off)
	}
	if row, _ := programRegistrationNow(k.run.d, k.key); row.State != registration.StateDisabled {
		t.Fatalf("the Turn off did not apply: %+v", row)
	}
	if !k.registry.providers.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	row, ok := programRegistrationNow(k.run.d, identity.NormalizeSubjectProgram(program))
	if !ok || row.State != registration.StateDisabled {
		t.Fatalf("the Turn off did not stand: %+v", row)
	}
}

// A registration whose program is still installed, or lies outside the
// tools folder, is never taken over.
func TestPackageTakeoverLeavesAPresentProgram(t *testing.T) {
	k, program := takeoverFixture(t)
	copyProgram(t, program, k.program)
	if k.registry.providers.takePackageNamesOver(t.Context()) {
		t.Fatal("a registration of a present program was taken over")
	}
	if _, ok := programRegistrationNow(k.run.d, k.key); !ok {
		t.Fatal("the present program lost its registration")
	}
	if err := os.Remove(k.program); err != nil {
		t.Fatal(err)
	}
	k.registry.providers.installation = filepath.Join(t.TempDir(), oasetup.InstallationDeclarationsDir)
	if k.registry.providers.takePackageNamesOver(t.Context()) {
		t.Fatal("a registration outside the tools folder was taken over")
	}
}
