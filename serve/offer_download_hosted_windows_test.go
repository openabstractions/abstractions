package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	router "github.com/openabstractions/abstraction-router/go"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A single-file chat model an installed package offers in its models.json is
// downloaded by a real Download job from a server on 127.0.0.1 with its true
// digest, as the Panel's Download button submits it, and the runtime's
// Proven hook takes the file. The inventory refresh then hands the model
// host's reconciler what the declared stores hold, as runtime_inventory.go
// does, with what the runtime's model store holds, as the router reads it. The package's
// provider must host the offer as one recipe and the router must list it.
func TestADownloadedPackageOfferIsHosted(t *testing.T) {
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

	bed := newPackBed(t, nil)
	body := append([]byte("GGUF\x03\x00\x00\x00"), bytes.Repeat([]byte{0x5a}, 8<<10)...)
	digest := sha256Digest(body)
	const model = "echo-chat"
	bed.files["echo.gguf"] = body
	offer := registration.ModelOffer{Model: model, Title: "Echo Chat", Engine: engine, Modalities: []string{router.ProfileChat}, License: "MIT",
		Files: []registration.OfferFile{{Role: "weights", Name: "echo.gguf", Artifact: request.Artifact{Digest: digest, Size: int64(len(body))},
			Sources: []request.Source{{Scheme: "http", Locator: bed.server.URL + "/echo.gguf"}}}}}
	list := registration.ModelOffers{Offers: []registration.ModelOffer{offer}}
	if err := os.WriteFile(filepath.Join(root, packageOffersFile), registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := p.packageRootOffers(); len(got) != 1 {
		t.Fatalf("the package root offers %d lists", len(got))
	}

	if got := bed.download("echo.gguf", body, packTestOperator); !bytes.Equal(got, body) {
		t.Fatal("the download's result is not the offered file")
	}
	if heldTimes(bed.packing, digest) != 1 {
		t.Fatalf("the runtime's model store does not hold the download; log:\n%s", bed.logs)
	}

	// The declared stores hold nothing of the download: it went to Download's
	// own store and the runtime's model store.
	p.heldPlacing = bed.packing.heldPlacing
	p.storeLists.useDownloadRoot(filepath.Join(bed.state, "jobs"))
	declared := storageservice.ComposedInventory{Stores: readStores("models")}
	also := bed.packing.packagesHeld()
	if _, err := p.reconcileModelHostHolding(t.Context(), declared, also, func(string, string) bool { return false }); err != nil {
		t.Fatal(err)
	}
	after, _ := programRegistrationNow(k.run.d, key)
	facet := after.Spec.Providers[0]
	routerHeld := append(heldObjects(declared), also...)
	hosted := slices.Contains(facet.Models, registration.ScopedModel{Modality: router.ProfileChat, Model: model})
	recipe := slices.ContainsFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == model })
	listed := offeredModelListed(t, facet, routerHeld, model)
	if !hosted || !recipe || !listed {
		t.Fatalf("the downloaded offer is not usable: hosted %v, recipe %v, listed %v; recipes %+v", hosted, recipe, listed, facet.Recipes)
	}
	// The model store's file is named by its hard link in the runtime's
	// held folder: the same file as the download's plain copy.
	object := heldPlaceKey(digest) + "/echo.gguf"
	want := []registration.RecipeObject{{Role: "weights", Digest: digest}, {Role: "weights", Store: packageStoreName, Object: object}}
	if i := slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == model }); !sameObjects(facet.Recipes[i].Objects, want) {
		t.Fatalf("recipe: %+v", facet.Recipes[i])
	}
	placer, plain, ok := bed.packing.heldPlacing(p.heldFolder())
	source, found := plain(digest)
	if !ok || !found {
		t.Fatal("the model catalogue has no plain file of the download")
	}
	link := filepath.Join(placer.(heldPlaces).root, filepath.FromSlash(object))
	if same, err := identity.SameFile(link, source); err != nil || !same {
		t.Fatalf("the held name is not the downloaded file: %v %v", same, err)
	}
	if wrote, err := p.reconcileModelHostHolding(t.Context(), declared, also, func(string, string) bool { return false }); err != nil || wrote != "" {
		t.Fatalf("an unchanged holding rewrote the package: %q %v", wrote, err)
	}
}
