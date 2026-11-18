package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	router "github.com/openabstractions/abstraction-router/go"
)

// Replacing a registration keeps the earlier facet's recipes for the models
// it still serves and its engines, and no configuration key; a package
// program's facet gets its package's offer recipes and the first card.
func TestProviderAddKeepsEarlierRecipes(t *testing.T) {
	tools := t.TempDir()
	program := filepath.Join(tools, "pytorchd.exe")
	if err := os.WriteFile(program, []byte("fixture program"), 0o755); err != nil {
		t.Fatal(err)
	}
	restore := packageToolsFolder
	packageToolsFolder = func() string { return tools }
	t.Cleanup(func() { packageToolsFolder = restore })
	offer, ok := packageRecipe("pytorch", "z-image-turbo", router.ProfileImage)
	if !ok {
		t.Fatal("the PyTorch package offers no z-image-turbo recipe")
	}
	kept := registration.ModelRecipe{Model: "hummingbird-xt-i2v", Engine: "pytorch", Modalities: []string{router.ProfileVideo, router.ProfileImage}}
	dropped := registration.ModelRecipe{Model: "gone", Engine: "pytorch", Modalities: []string{router.ProfileVideo}}
	earlier := registration.ProviderFacet{Name: "pytorch", Endpoint: "pytorch", Services: []string{"abstraction.inference/video@1"},
		Recipes: []registration.ModelRecipe{kept, dropped}, Engines: []registration.EngineFact{{ID: "pytorch", Name: "Diffusers"}}, ConfigKeys: []string{"k"}}
	current := registration.Registration{Revision: "r1", Spec: registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{earlier}}}
	f := &modelHostOperatorFixture{page: registration.Page{Outcome: registration.OutcomePage, Registrations: []registration.Registration{current}}, outcome: registration.OutcomeApplied}
	spec := registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{{Name: "pytorch", Endpoint: "pytorch",
		Services: []string{"abstraction.inference/video@1", "abstraction.inference/image@1"},
		Models:   []registration.ScopedModel{{Model: "hummingbird-xt-i2v", Modality: router.ProfileVideo}, {Model: "z-image-turbo", Modality: router.ProfileImage}}}}}
	prepareProviderFacets(t.Context(), &spec)
	if _, err := writeProviderRegistration(context.Background(), f, spec); err != nil {
		t.Fatal(err)
	}
	if f.expected != "r1" || len(f.spec.Providers) != 1 {
		t.Fatalf("replaced %q with %+v", f.expected, f.spec)
	}
	got := f.spec.Providers[0]
	if !slices.Contains(got.Resources, "card:0") || len(got.ConfigKeys) != 0 ||
		!slices.ContainsFunc(got.Engines, func(e registration.EngineFact) bool { return e.ID == "pytorch" }) {
		t.Fatalf("defaults and engines: %+v", got)
	}
	var models []string
	for _, recipe := range got.Recipes {
		models = append(models, recipe.Model)
		if recipe.Model == kept.Model && !slices.Equal(recipe.Modalities, []string{router.ProfileVideo}) {
			t.Fatalf("the kept recipe serves %v", recipe.Modalities)
		}
		if recipe.Model == offer.Model && !slices.Equal(recipe.Objects, offer.Objects) {
			t.Fatalf("the offer recipe names %+v", recipe.Objects)
		}
	}
	if slices.Sort(models); !slices.Equal(models, []string{"hummingbird-xt-i2v", "z-image-turbo"}) {
		t.Fatalf("recipes for %v", models)
	}
}

// A program that only shares the file name of a package's provider program
// gets none of the package's defaults.
func TestProviderAddFindsThePackageByFileIdentity(t *testing.T) {
	tools, elsewhere := t.TempDir(), t.TempDir()
	for _, folder := range []string{tools, elsewhere} {
		if err := os.WriteFile(filepath.Join(folder, "pytorchd.exe"), []byte("fixture program"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	restore := packageToolsFolder
	packageToolsFolder = func() string { return tools }
	t.Cleanup(func() { packageToolsFolder = restore })
	if id := packageOfProgram(t.Context(), filepath.Join(tools, "pytorchd.exe")); id != "pytorch" {
		t.Fatalf("the installed program names package %q", id)
	}
	spec := registration.RegistrationSpec{Program: filepath.Join(elsewhere, "pytorchd.exe"), Providers: []registration.ProviderFacet{{Name: "mine",
		Services: []string{"abstraction.inference/image@1"}, Models: []registration.ScopedModel{{Modality: router.ProfileImage, Model: "z-image-turbo"}}}}}
	prepareProviderFacets(t.Context(), &spec)
	if f := spec.Providers[0]; len(f.Resources) != 0 || len(f.Recipes) != 0 {
		t.Fatalf("a copy elsewhere got %+v", f)
	}
}

// The registered program's image is held from before the residency edit to
// the write: no writer can open it meanwhile, and a recheck of the held image
// passes.
func TestProviderAddHoldsProgramThroughWrite(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the image is held on Windows")
	}
	program := recordingModelHost(t, t.TempDir())
	held, err := holdRegistrationProgram(t.Context(), registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{{Name: "p"}}})
	if err != nil || held == nil {
		t.Fatalf("hold: %v %v", held, err)
	}
	if file, err := os.OpenFile(program, os.O_WRONLY, 0); err == nil {
		file.Close()
		held.Close()
		t.Fatal("the held program opened for writing")
	}
	if err := held.Recheck(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(program, os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("the released program: %v", err)
	}
	file.Close()
}
