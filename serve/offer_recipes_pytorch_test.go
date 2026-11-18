package main

import (
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// pyTorchImageHost is the router host the runtime builds for a pytorchd
// declaration serving models, with the provider's set table projected.
func pyTorchImageHost(t *testing.T, models ...string) *router.Host {
	t.Helper()
	profiles := []string{router.ProfileImage}
	host, err := router.NewNative("pytorch-image", "fixture", listen.ServerExpectation{}, models, profiles)
	if err != nil {
		t.Fatal(err)
	}
	projectOfferRecipes(host, "pytorch", models, profiles)
	return host
}

// pictureStoreHolds is the composed inventory of OA's picture store holding
// files by hashed evidence, as inventoryd reports a Setup store's pinned
// catalogue files.
func pictureStoreHolds(files []catalogSetFile, evidence content.Evidence) storageservice.ComposedInventory {
	var composed storageservice.ComposedInventory
	for _, f := range files {
		composed.Objects = append(composed.Objects, content.ObjectHolders{Store: "oa-picture",
			Object: content.Object{Locator: "flux2-klein-4b/" + f.Locators[len(f.Locators)-1], Size: f.Size,
				Digest: "sha256:" + f.SHA256, Evidence: evidence}})
	}
	return composed
}

// The router lists a declared PyTorch image set only while the inventory
// holds every one of its files by hashed evidence, in any store; with its
// files present Z-Image-Turbo is offered under image and a pick would load
// it, and it is hidden once one file leaves.
func TestPyTorchImageSetListedOnlyWhileItsFilesAreHeld(t *testing.T) {
	models := []string{"image:flux2-klein-4b-compact", "image:z-image-turbo"}
	host := pyTorchImageHost(t, models...)
	if len(host.EngineObjects) != len(flux2Klein4BCompactSet.Files)+len(zImageTurboSet.Files) {
		t.Fatalf("projected %d files", len(host.EngineObjects))
	}
	routes := router.New(host)

	// Nothing held: the host serves nothing and says why.
	routes.SetHeld(heldObjects(storageservice.ComposedInventory{}))
	if got := offeredNames(t, routes, router.ProfileImage); len(got) != 0 {
		t.Fatalf("offered %v with no files held", got)
	}
	states, _, _, _, _ := routes.Residency(false)
	if len(states) != 1 || states[0].Servable || states[0].Why != "engine:not_installed:pytorch-image" {
		t.Fatalf("host state = %+v", states)
	}

	// Z-Image's files held; the compact Klein's transformer is not.
	held := pictureStoreHolds(zImageTurboSet.Files, content.EvidenceHashed)
	routes.SetHeld(heldObjects(held))
	if got := offeredNames(t, routes, router.ProfileImage); !slices.Equal(got, []string{"z-image-turbo"}) {
		t.Fatalf("image offers %v", got)
	}
	decision, _ := routes.Route(router.Request{Model: "z-image-turbo", Profile: router.ProfileImage})
	if decision == nil || decision.Verdict != router.WouldLoad {
		t.Fatalf("pick = %+v", decision)
	}

	// Every compact Klein file is held too, in another store.
	both := pictureStoreHolds(zImageTurboSet.Files, content.EvidenceHashed)
	for _, o := range pictureStoreHolds(flux2Klein4BCompactSet.Files, content.EvidenceHashed).Objects {
		o.Store = "comfyui"
		both.Objects = append(both.Objects, o)
	}
	routes.SetHeld(heldObjects(both))
	if got := offeredNames(t, routes, router.ProfileImage); !slices.Equal(got, []string{"flux2-klein-4b-compact", "z-image-turbo"}) {
		t.Fatalf("image offers %v", got)
	}

	// The Z-Image transformer leaves: Z-Image is hidden.
	gone := both
	gone.Objects = slices.DeleteFunc(slices.Clone(both.Objects), func(o content.ObjectHolders) bool {
		return o.Object.Digest == "sha256:"+zImageTurboSet.Files[0].SHA256
	})
	routes.SetHeld(heldObjects(gone))
	if got := offeredNames(t, routes, router.ProfileImage); !slices.Equal(got, []string{"flux2-klein-4b-compact"}) {
		t.Fatalf("image offers %v after the transformer left", got)
	}

	// Named evidence establishes nothing.
	routes.SetHeld(heldObjects(pictureStoreHolds(zImageTurboSet.Files, content.EvidenceNamed)))
	if got := offeredNames(t, routes, router.ProfileImage); len(got) != 0 {
		t.Fatalf("named evidence offered %v", got)
	}
}

func TestPyTorchSetsRequireShippedImageOrExplicitRecipe(t *testing.T) {
	tools := installedPerMachine(t)
	name := oaProgramFiles([]string{"pytorchd"})[0]
	installed := filepath.Join(tools, name)
	custom := filepath.Join(t.TempDir(), name)
	for _, program := range []string{installed, custom} {
		if err := os.WriteFile(program, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	p := &runtimeProviders{installation: filepath.Join(tools, installationDeclarationsDir)}
	file := providerFile{Declaration: providerDeclaration{Name: pytorchName, Program: custom}}
	if p.installedPackageProgram(t.Context(), file, oaProgramFiles([]string{"pytorchd"})[0], currentImageName, shippedProviderImages) {
		t.Fatal("a custom image with the same program and provider names claimed installed recipes")
	}
	file.Declaration.Program = installed
	if !p.installedPackageProgram(t.Context(), file, oaProgramFiles([]string{"pytorchd"})[0], currentImageName, shippedProviderImages) {
		t.Fatal("the exact installed image lost its recipe projection")
	}
	models := []string{"image:z-image-turbo", "image:unknown-set"}
	legacy := pyTorchImageHost(t, models...)
	typed, err := router.NewNative(legacy.Name, "fixture", listen.ServerExpectation{}, models, []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	facet := registration.ProviderFacet{
		Engines: []registration.EngineFact{{ID: "pytorch", Name: "pytorch"}},
		Models:  []registration.ScopedModel{{Modality: router.ProfileImage, Model: "z-image-turbo"}},
	}
	projectProviderEngineGuide(typed, &facet, engineSource(typed.BindingID))
	if len(typed.EngineObjects) != 0 {
		t.Fatal("an engine fact alone projected managed recipe objects")
	}
	typed.Engines = nil
	attachPackageRecipes(&facet, "pytorch")
	projectProviderEngineGuide(typed, &facet, engineSource(typed.BindingID))
	if len(typed.EngineObjects) != len(zImageTurboSet.Files) ||
		!reflect.DeepEqual(typed.EngineObjects, legacy.EngineObjects) || !slices.Equal(typed.Engines, legacy.Engines) {
		t.Fatalf("typed recipes differ from installed projection: %+v %+v", typed.EngineObjects, typed.Engines)
	}
}

// The video set the PyTorch package runs without offering it resolves from
// the package's data: its recipe and keep pins come from model_sets.json,
// and neither page list of offers names it.
func TestPyTorchSetNotOfferedResolvesFromPackageData(t *testing.T) {
	recipe, ok := packageRecipe("pytorch", "hummingbird-xt-i2v", "video")
	if !ok || len(recipe.Objects) != 10 || recipe.Objects[0].Role != "transformer" ||
		recipe.Objects[0].Digest != "sha256:6937e10a78a130d5f3a4d44705db476d98af5932b3cad1e011180294ca2b8291" {
		t.Fatalf("hummingbird-xt-i2v recipe %+v %v", recipe, ok)
	}
	if !compiledArchiveModelPins()[recipe.Objects[0].Digest] {
		t.Fatal("the set's transformer is no keep pin")
	}
	for _, offer := range product.CatalogEngineOffers("pytorch") {
		if offer.Model == "hummingbird-xt-i2v" {
			t.Fatal("the catalog's offers list the set not offered")
		}
	}
	for _, offer := range product.EngineOffers(t.Context(), "pytorch") {
		if offer.Model == "hummingbird-xt-i2v" {
			t.Fatal("the installed or catalog offers list the set not offered")
		}
	}
}

// A registration that copies an engine package's offer recipes but runs
// another program under another name gains no recipe from the package and
// still has its image pinned and rechecked; so does the package's own
// provider under its own name.
func TestCopiedOfferRecipesGainNothingAndAreRechecked(t *testing.T) {
	tools := installedPerMachine(t)
	name := oaProgramFiles([]string{"pytorchd"})[0]
	if err := os.WriteFile(filepath.Join(tools, name), []byte("installed"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "copycat.exe")
	if err := os.WriteFile(other, []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{installation: filepath.Join(tools, installationDeclarationsDir)}
	if id, ok := p.offerPackage(t.Context(), providerFile{Declaration: providerDeclaration{Name: "copycat", Program: other}}); ok {
		t.Fatalf("another program gained package %q's recipes", id)
	}
	recipe, ok := packageRecipe("pytorch", "z-image-turbo", router.ProfileImage)
	if !ok {
		t.Fatal("no offer recipe")
	}
	slices.Reverse(recipe.Objects)
	copied := registration.RegistrationSpec{Providers: []registration.ProviderFacet{{Name: "copycat", Recipes: []registration.ModelRecipe{recipe}}}}
	if !carriesOfferRecipe(copied) {
		t.Fatal("a copied offer recipe skipped the image recheck")
	}
	copied.Providers[0].Name = pytorchName
	if !carriesOfferRecipe(copied) {
		t.Fatal("the package's own provider skipped the image recheck")
	}
	copied.Providers[0].Recipes[0].Objects = copied.Providers[0].Recipes[0].Objects[1:]
	if !carriesOfferRecipe(copied) {
		t.Fatal("a recipe for the package's engine with other files skipped the image recheck")
	}
	copied.Providers[0].Recipes[0].Engine = "another-engine"
	if carriesOfferRecipe(copied) {
		t.Fatal("a recipe for an engine no package lists counted as an offer recipe")
	}
}

// A pin taken for a registration carrying an offer recipe holds through a
// legacy observation after the installed package's offers changed, and ends
// once the program's registration carries no such recipe.
func TestOfferRecipePinHoldsUntilTheRecipeLeaves(t *testing.T) {
	recipe, ok := packageRecipe("pytorch", "z-image-turbo", router.ProfileImage)
	if !ok {
		t.Fatal("no offer recipe")
	}
	const key = `c:\tools\pytorchd.exe`
	pinned := applicationV3Source{Program: key, FileKey: "file", ImageSHA256: strings.Repeat("a", 64)}
	s := &applicationV3Registrations{
		programs: map[string]registration.Registration{key: {Spec: registration.RegistrationSpec{Program: key,
			Providers: []registration.ProviderFacet{{Name: "pytorch-image", Recipes: []registration.ModelRecipe{recipe}}}}}},
		programSources: map[string]applicationV3Source{key: pinned},
		legacyPrograms: map[string]registration.Registration{},
	}
	old := packageSets
	packageSets = func(string) []registration.ModelOffer { return nil }
	t.Cleanup(func() { packageSets = old })
	observed := applicationV3Source{Program: key, FileKey: "file"}
	s.keepProgramSource(key, observed)
	if s.programSources[key].ImageSHA256 != pinned.ImageSHA256 {
		t.Fatal("a changed package offer ended the pin")
	}
	s.programs[key] = registration.Registration{Spec: registration.RegistrationSpec{Program: key,
		Providers: []registration.ProviderFacet{{Name: "pytorch-image"}}}}
	s.keepProgramSource(key, observed)
	if s.programSources[key].ImageSHA256 != "" {
		t.Fatal("the pin outlived the recipe")
	}
}

// A signed program of another maker updated in place keeps its file key and
// signer and changes its bytes. Unpinned, as such a program was at
// 4462d8710d, the update reads as unchanged; pinned, it reads as changed.
// A signed program takes the offer pin only as the package's own provider;
// an unsigned program naming a package's engine takes it.
func TestSignedProgramNamingAPackageEngineUpdatesInPlace(t *testing.T) {
	held := &heldApplicationManifest{Code: identity.Code{Subject: "Another Maker", Trusted: true}, Proof: identity.ProofSigned}
	source := applicationV3Source{FileKey: applicationV3HeldKey(held), Code: held.Code, Proof: held.Proof}
	if reason := observedProviderChangeReason(held, strings.Repeat("b", 64), source); reason != "" {
		t.Fatalf("an unpinned signed update read as %q", reason)
	}
	source.ImageSHA256 = strings.Repeat("a", 64)
	if reason := observedProviderChangeReason(held, strings.Repeat("b", 64), source); reason != "identity:changed" {
		t.Fatalf("a pinned signed update read as %q", reason)
	}
	// lemonaded's package lists no engine IDs: its recipes took no pin at
	// 4462d8710d and take none now.
	for id, pinned := range map[string]bool{"pytorch": true, "lemonade": false} {
		sets := product.CatalogEngineSets(id)
		if len(sets) == 0 {
			continue
		}
		set := sets[0]
		modality := set.Modalities[0]
		manifest, _ := product.CatalogEnginePackage(id)
		own := registration.RegistrationSpec{Providers: []registration.ProviderFacet{{Name: manifest.Name, Recipes: []registration.ModelRecipe{offerRecipe(set, modality)}}}}
		if takesOfferPin(t.Context(), own, false) != pinned {
			t.Fatalf("%s: the package's signed provider with the offer's files pinned %t", id, !pinned)
		}
		copied := registration.RegistrationSpec{Providers: []registration.ProviderFacet{{Name: "maker", Recipes: own.Providers[0].Recipes}}}
		if takesOfferPin(t.Context(), copied, false) {
			t.Fatalf("%s: another maker's signed program with the offer's files took a pin", id)
		}
		named := own
		named.Providers = []registration.ProviderFacet{{Name: "maker", Recipes: []registration.ModelRecipe{{Model: set.Model, Engine: set.Engine, Modalities: []string{modality},
			Objects: []registration.RecipeObject{{Role: "weights", Digest: "sha256:" + strings.Repeat("c", 64)}}}}}}
		if takesOfferPin(t.Context(), named, false) {
			t.Fatalf("%s: a signed program naming only the engine took a pin", id)
		}
		if takesOfferPin(t.Context(), named, true) != pinned {
			t.Fatalf("%s: an unsigned program naming the engine pinned %t", id, !pinned)
		}
	}
}
