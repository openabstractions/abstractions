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
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A three-part set an installed package offers is hosted when OA's picture
// store holds its three files as the entries of one manifest, each pinned by
// its digest, and the content store holds hard links to them as bare
// objects. The fixture package serves chat; the set keeps that modality.
// objects. The facet gets one recipe whose store objects are the entries'
// own locators in the picture store, never the manifest id.
func TestHeldPictureSetIsHosted(t *testing.T) {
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
	// The stable-diffusion.cpp package's manifest: three required parts.
	manifest, err := os.ReadFile(filepath.Join("..", "adopters", "sdcpp", "manifest", enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	row, _ := programRegistrationNow(k.run.d, key)
	engine := row.Spec.Providers[0].Engines[0].ID
	const model = "echo-set"
	roles := []string{"diffusion_model", "text_encoder", "vae"}
	offer := registration.ModelOffer{Model: model, Title: "Echo Set", Engine: engine, Modalities: []string{"chat"}, License: "MIT"}
	var entries []content.Entry
	var links []content.ObjectHolders
	for i, role := range roles {
		digest := "sha256:" + strings.Repeat(string(rune('a'+i))+"1", 32)
		offer.Files = append(offer.Files, registration.OfferFile{Role: role, Name: role + ".safetensors", Artifact: request.Artifact{Digest: digest, Size: 4096},
			Sources: []request.Source{{Scheme: "https", Locator: "https://example.invalid/" + role}}})
		entries = append(entries, content.Entry{Role: role, Digest: digest, Size: 4096, Evidence: content.EvidenceHashed, Locator: "echo-set/" + role + ".safetensors"})
		links = append(links, content.ObjectHolders{Store: "runtime-content", Object: content.Object{Locator: "sha256/" + digest[7:], Size: 4096, Digest: digest, Evidence: content.EvidenceHashed}})
	}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	set := content.ManifestHolders{Manifest: content.Manifest{ID: "echo-set-manifest", Store: setupPictureStore, Entries: entries}}
	composed := storageservice.ComposedInventory{Stores: readStores(setupPictureStore, "runtime-content"), Manifests: []content.ManifestHolders{set}, Objects: links}
	if _, err := p.reconcileModelHost(t.Context(), composed, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	facet := after.Spec.Providers[0]
	var recipes []registration.ModelRecipe
	for _, r := range facet.Recipes {
		if r.Model == model {
			recipes = append(recipes, r)
		}
	}
	if len(recipes) != 1 || !slices.Contains(facet.Models, registration.ScopedModel{Modality: "chat", Model: model}) {
		t.Fatalf("the held set is not one hosted model: models %+v recipes %+v", facet.Models, facet.Recipes)
	}
	var want []registration.RecipeObject
	for _, e := range entries {
		want = append(want, registration.RecipeObject{Role: e.Role, Digest: e.Digest}, registration.RecipeObject{Role: e.Role, Store: setupPictureStore, Object: e.Locator})
	}
	if !sameObjects(recipes[0].Objects, want) {
		t.Fatalf("recipe objects %+v, want %+v", recipes[0].Objects, want)
	}
}
