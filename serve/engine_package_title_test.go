package main

import (
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// An engine package of an invented engine gives its review title from its
// manifest, else from its declaration, with no Go code naming it.
func TestEnginePackageTitleComesFromThePackage(t *testing.T) {
	root := filepath.Join(t.TempDir(), "tools", enginePackagesDir, "inventedengine")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "invented-provider.exe")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("invented-provider.exe", "")
	declared := registration.RegistrationSpec{Program: "invented-provider.exe", Providers: []registration.ProviderFacet{{Name: "invented",
		Arguments: []string{"serve"}, Endpoint: "invented", Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{},
		Activation: registration.ActivationOnDemand, Resources: []string{}, Models: []registration.ScopedModel{},
		RequiredExtensions: []registration.RequiredExtension{}, Engines: []registration.EngineFact{{ID: "invented", Name: "Invented Engine"}},
		Recipes: []registration.ModelRecipe{}}}, Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	write(packageDeclarationFile, string(registration.EncodeRegistrationSpec(&declared)))
	spec := registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{{Name: "invented"}}}
	if got := groupedEngineReviewTitle(spec); got != "Invented Engine" {
		t.Fatalf("title from the declaration = %q", got)
	}
	manifest, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(manifest)
	if err != nil {
		t.Fatal(err)
	}
	m.Title = "OpenAbstractions for Invented"
	write(enginePackageManifest, string(engine.Encode(m)))
	if got := groupedEngineReviewTitle(spec); got != "OpenAbstractions for Invented" {
		t.Fatalf("title from the manifest = %q", got)
	}
	outside := registration.RegistrationSpec{Program: filepath.Join(t.TempDir(), "invented-provider.exe"), Providers: spec.Providers}
	if got := groupedEngineReviewTitle(outside); got != "" {
		t.Fatalf("a program outside a package root has title %q", got)
	}
}
