package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// hashedGGUF is a model file a store holds under id with its digest proved
// by hashing.
func hashedGGUF(store, id, digest string, descriptor map[string]string) content.ManifestHolders {
	m := heldGGUF(store, id, digest, descriptor)
	m.Manifest.Entries[0].Evidence = content.EvidenceHashed
	return m
}

// offeredModelListed reports whether a router over facet's recipes, with
// held as what storage holds, lists model for chat.
func offeredModelListed(t *testing.T, facet registration.ProviderFacet, held []router.HeldObject, model string) bool {
	t.Helper()
	var models []string
	for _, m := range facet.Models {
		if m.Modality == router.ProfileChat {
			models = append(models, "chat:"+m.Model)
		}
	}
	host, err := router.NewNative(facet.Name, "fixture", listen.ServerExpectation{}, models, []string{router.ProfileChat})
	if err != nil {
		t.Fatal(err)
	}
	projectProviderEngineGuide(host, &facet, "")
	routes := router.New(host)
	routes.SetHeld(held)
	routes.Survey()
	offers, _, err := routes.Offer(router.Request{Profile: router.ProfileChat, Placement: router.PlacementLocal})
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(offers, func(o router.Offer) bool { return slices.Contains(o.Names, model) })
}

// An offer in the package root's models.json whose files the stores hold by
// hashed digest becomes one hosted model of the package's provider: its
// scoped model and one recipe with a digest object and a store object per
// role. The weights file is not hosted a second time under its family. When
// one file leaves, its store object goes and the router hides the model.
func TestHeldOfferBecomesHostedRecipe(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	key := identity.NormalizeSubjectProgram(program)
	root := filepath.Dir(program)
	tools := filepath.Dir(filepath.Dir(root))
	saved := standingInstallFolders
	t.Cleanup(func() { standingInstallFolders = saved })
	standingInstallFolders = func() []string { return []string{tools} }

	row, ok := programRegistrationNow(k.run.d, key)
	if !ok || len(row.Spec.Providers) != 1 || len(row.Spec.Providers[0].Engines) == 0 {
		t.Fatalf("the package's registration: %+v", row)
	}
	engine := row.Spec.Providers[0].Engines[0].ID
	weights, projector := "sha256:"+strings.Repeat("a1", 32), "sha256:"+strings.Repeat("b2", 32)
	const model = "echo-vision"
	offer := registration.ModelOffer{Model: model, Title: "Echo Vision", Engine: engine, Modalities: []string{router.ProfileChat}, License: "MIT",
		Files: []registration.OfferFile{
			{Role: "weights", Name: "echo.gguf", Artifact: request.Artifact{Digest: weights, Size: 1 << 20}, Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/echo.gguf"}}},
			{Role: "projector", Name: "mmproj.gguf", Artifact: request.Artifact{Digest: projector, Size: 1 << 10}, Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/mmproj.gguf"}}},
		}}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := p.packageRootOffers(); len(got) != 1 {
		t.Fatalf("the package root offers %d lists", len(got))
	}

	both := storageservice.ComposedInventory{Stores: readStores("models"), Manifests: []content.ManifestHolders{
		hashedGGUF("models", "echo-object", weights, map[string]string{"family": "echo-family"}),
		hashedGGUF("models", "mmproj-object", projector, map[string]string{"architecture": "clip"}),
	}}
	idle := func(string, string) bool { return false }
	if _, err := p.reconcileModelHost(t.Context(), both, idle); err != nil {
		t.Fatal(err)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	facet := after.Spec.Providers[0]
	if !slices.Contains(facet.Models, registration.ScopedModel{Modality: router.ProfileChat, Model: model}) {
		t.Fatalf("models: %+v", facet.Models)
	}
	i := slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == model })
	if i < 0 {
		t.Fatalf("no recipe for the held offer: %+v", facet.Recipes)
	}
	want := []registration.RecipeObject{
		{Role: "weights", Digest: weights}, {Role: "weights", Store: "models", Object: "echo-object"},
		{Role: "projector", Digest: projector}, {Role: "projector", Store: "models", Object: "mmproj-object"},
	}
	if recipe := facet.Recipes[i]; recipe.Engine != engine || !sameObjects(recipe.Objects, want) {
		t.Fatalf("recipe: %+v", recipe)
	}
	for _, r := range facet.Recipes {
		if r.Model != model && slices.ContainsFunc(r.Objects, func(o registration.RecipeObject) bool { return o.Object == "echo-object" }) {
			t.Fatalf("the weights file is hosted again as %s", r.Model)
		}
	}
	if !offeredModelListed(t, facet, heldObjects(both), model) {
		t.Fatal("the router does not list the held offer")
	}
	if wrote, err := p.reconcileModelHost(t.Context(), both, idle); err != nil || wrote != "" {
		t.Fatalf("an unchanged inventory rewrote the package: %q %v", wrote, err)
	}

	one := storageservice.ComposedInventory{Stores: both.Stores, Manifests: both.Manifests[:1]}
	if _, err := p.reconcileModelHost(t.Context(), one, idle); err != nil {
		t.Fatal(err)
	}
	after, _ = programRegistrationNow(k.run.d, key)
	facet = after.Spec.Providers[0]
	i = slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == model })
	if i < 0 {
		t.Fatalf("the recipe left with one file: %+v", facet.Recipes)
	}
	if slices.ContainsFunc(facet.Recipes[i].Objects, func(o registration.RecipeObject) bool { return o.Object == "mmproj-object" }) {
		t.Fatalf("the projector's store object stayed: %+v", facet.Recipes[i])
	}
	if offeredModelListed(t, facet, heldObjects(one), model) {
		t.Fatal("the router lists a model one of whose files left")
	}
}

// A model the earlier version hosts from the offer's weights file stays the
// one hosted model of that file: the held offer adds no second recipe and
// asks nothing.
func TestHeldOfferKeepsTheEarlierHostedName(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	if !p.takePackageNamesOver(t.Context()) {
		t.Fatal("the package did not take the model host over")
	}
	key := identity.NormalizeSubjectProgram(program)
	root := filepath.Dir(program)
	tools := filepath.Dir(filepath.Dir(root))
	saved := standingInstallFolders
	t.Cleanup(func() { standingInstallFolders = saved })
	standingInstallFolders = func() []string { return []string{tools} }
	setPackageHosted(t, k, key, hostedModel{Name: "echo-family", Store: "models", Object: "echo-object"})
	row, _ := programRegistrationNow(k.run.d, key)
	engine := row.Spec.Providers[0].Engines[0].ID
	weights := "sha256:" + strings.Repeat("a1", 32)
	offer := registration.ModelOffer{Model: "echo-vision", Title: "Echo Vision", Engine: engine, Modalities: []string{router.ProfileChat}, License: "MIT",
		Files: []registration.OfferFile{{Role: "weights", Name: "echo.gguf", Artifact: request.Artifact{Digest: weights, Size: 1 << 20},
			Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/echo.gguf"}}}}}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	composed := storageservice.ComposedInventory{Stores: readStores("models"), Manifests: []content.ManifestHolders{
		hashedGGUF("models", "echo-object", weights, map[string]string{"family": "echo-family"}),
	}}
	if _, err := p.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	var holders []string
	for _, r := range after.Spec.Providers[0].Recipes {
		if slices.ContainsFunc(r.Objects, func(o registration.RecipeObject) bool { return o.Object == "echo-object" || o.Digest == weights }) {
			holders = append(holders, r.Model)
		}
	}
	if !slices.Equal(holders, []string{"echo-family"}) {
		t.Fatalf("the weights file is hosted as %v", holders)
	}
	if !k.run.d.lock(t.Context()) {
		t.Fatal("directory lock")
	}
	approval := k.run.d.v3.programApprovals[key]
	k.run.d.unlock()
	if approval.Pending {
		t.Fatalf("the held offer asked a question: %+v", approval)
	}
}

// A registration as .24 kept it, whose program is the core's own model host
// in the tools folder and whose engine is an installed package's, takes no
// recipe from that package's offer whose file this PC holds: its
// record keeps its revision, so its provider is not started again.
func TestAnEarlierModelHostTakesNoRecipe(t *testing.T) {
	k, program := takeoverFixture(t)
	p := k.registry.providers
	root := filepath.Dir(program)
	tools := filepath.Dir(filepath.Dir(root))
	saved := standingInstallFolders
	t.Cleanup(func() { standingInstallFolders = saved })
	standingInstallFolders = func() []string { return []string{tools} }
	before, ok := programRegistrationNow(k.run.d, k.key)
	if !ok || len(before.Spec.Providers) != 1 || len(before.Spec.Providers[0].Engines) == 0 {
		t.Fatalf("the kept registration: %+v", before)
	}
	if packageManifest(before.Spec.Program) != nil {
		t.Fatalf("the kept program %s reads a package manifest", before.Spec.Program)
	}
	weights := "sha256:" + strings.Repeat("c3", 32)
	offer := registration.ModelOffer{Model: "echo-kept", Title: "Echo Kept", Engine: before.Spec.Providers[0].Engines[0].ID, Modalities: []string{router.ProfileChat}, License: "MIT",
		Files: []registration.OfferFile{{Role: "weights", Name: "echo.gguf", Artifact: request.Artifact{Digest: weights, Size: 1 << 20},
			Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/echo.gguf"}}}}}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := p.packageRootOffers(); len(got) != 1 {
		t.Fatalf("the package root offers %d lists", len(got))
	}
	composed := storageservice.ComposedInventory{Stores: readStores("models"), Manifests: []content.ManifestHolders{
		hashedGGUF("models", "echo-object", weights, map[string]string{"architecture": "llama"}),
	}}
	if _, err := p.reconcileHeldOffers(t.Context(), composed, nil, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	after, _ := programRegistrationNow(k.run.d, k.key)
	if after.Revision != before.Revision || len(after.Spec.Providers[0].Recipes) != len(before.Spec.Providers[0].Recipes) {
		t.Fatalf("the kept model host took the offer: revision %s to %s, recipes %+v", before.Revision, after.Revision, after.Spec.Providers[0].Recipes)
	}
}
