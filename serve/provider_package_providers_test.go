package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// twoProviderPackage writes the package root tools\engines\acme\ whose
// declaration.json declares acme-pictures and acme-video for one program.
func twoProviderPackage(t *testing.T, tools, image string) string {
	t.Helper()
	root := filepath.Join(tools, enginePackagesDir, "acme")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, shippedFixtureProgram("acme-provider.exe"))
	copyProgram(t, image, program)
	facet := func(name, contract string) registration.ProviderFacet {
		return registration.ProviderFacet{Name: name, Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: name,
			Services: []string{contract}, Activation: registration.ActivationOnDemand}
	}
	spec := registration.RegistrationSpec{Program: filepath.Base(program), Providers: []registration.ProviderFacet{
		facet("acme-pictures", "abstraction.inference/image@1"), facet("acme-video", "abstraction.inference/video@1")}}
	raw, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

// A package that declares two providers registers both for its one program,
// each with product standing; a name it does not declare has none, and the
// person turning one name off leaves the other enabled.
func TestEnginePackageDeclaresTwoProviders(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	tools, signed := packageFixture(t, p)
	program := twoProviderPackage(t, tools, self)
	*signed = append(*signed, program)
	installed := p.installedDeclarations(nil)
	var names []string
	for _, f := range installed {
		if f.PackageRoot != "" {
			names = append(names, f.Declaration.Name)
			if p.standing(f) != wire.ProductStandingProduct {
				t.Errorf("%s has no product standing", f.Declaration.Name)
			}
		}
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"acme-pictures", "acme-video"}) {
		t.Fatalf("the package's declarations read as %v", names)
	}
	if !p.packageStanding(program, "acme-video") || p.packageStanding(program, "acme-chat") {
		t.Fatal("standing does not follow the names the package declares")
	}
	undeclared := providerFile{Source: declarationSourceOperator, DeclaredBy: program, Declaration: providerDeclaration{Name: "acme-chat", Program: program}}
	if p.shippedProvider(undeclared) || p.packageDeclarer(undeclared) {
		t.Fatal("a name the package does not declare has standing")
	}

	if err := p.setDisabledObserved(t.Context(), "acme-video", true, nil, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	pictures := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "acme-pictures"}
	i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, pictures) })
	if i < 0 || rows[i].State != registration.StateEnabled {
		t.Fatalf("with acme-video turned off, acme-pictures is not registered and enabled: %+v", rows)
	}
}

// A package that declares one name twice is left out whole.
func TestEnginePackageWithADuplicateNameIsLeftOut(t *testing.T) {
	p, _, self := registry3LegacyFixture(t)
	tools, signed := packageFixture(t, p)
	program := twoProviderPackage(t, tools, self)
	*signed = append(*signed, program)
	raw := []byte(`{"program":"` + filepath.Base(program) + `","providers":[` +
		`{"name":"acme-video","arguments":["serve"],"endpoint":"a","services":["abstraction.inference/video@1"],"activation":"on_demand"},` +
		`{"name":"acme-video","arguments":["serve"],"endpoint":"b","services":["abstraction.inference/video@1"],"activation":"on_demand"}]}`)
	if err := os.WriteFile(filepath.Join(filepath.Dir(program), packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range p.installedDeclarations(nil) {
		if f.PackageRoot != "" {
			t.Fatalf("a package declaring one name twice was read: %+v", f.Declaration)
		}
	}
}
