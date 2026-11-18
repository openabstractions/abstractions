package main

import (
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The PyTorch declaration names every offered image set. A set whose files
// storage does not hold is in no list an app reads as available: the image
// offers, the host's installed count, and a route to it finds it not on disk.
func TestDeclaredSetNotHeldIsNeverOffered(t *testing.T) {
	saved := packageSets
	t.Cleanup(func() { packageSets = saved })
	packageSets = func(id string) []registration.ModelOffer { return product.CatalogEngineSets(id) }
	var models []string
	for _, set := range product.CatalogEngineSets("pytorch") {
		if slices.Equal(set.Modalities, []string{router.ProfileImage}) {
			models = append(models, "image:"+set.Model)
		}
	}
	if len(models) != 3 {
		t.Fatalf("the PyTorch package offers %v", models)
	}
	host, err := router.NewNative(pytorchTestName, "fixture", listen.ServerExpectation{}, models, []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	projectOfferRecipes(host, "pytorch", models, []string{router.ProfileImage})
	const held, notHeld = "flux2-klein-4b-compact", "z-image-turbo"
	var objects []router.HeldObject
	for _, object := range host.EngineObjects {
		for _, engine := range object.Engines {
			if engine.Model == held {
				objects = append(objects, router.HeldObject{Store: "oa-picture", Names: []string{held}, Digest: object.Digest, Evidence: content.EvidenceHashed})
			}
		}
	}
	if len(objects) == 0 {
		t.Fatal("no recipe objects for the held set")
	}
	routes := router.New(host)
	routes.SetHeld(objects)
	routes.Survey()
	offers, _, err := routes.Offer(router.Request{Profile: router.ProfileImage, Placement: router.PlacementLocal})
	if err != nil {
		t.Fatal(err)
	}
	var offered []string
	for _, offer := range offers {
		offered = append(offered, offer.Names...)
	}
	if !slices.Contains(offered, held) || slices.Contains(offered, notHeld) || slices.Contains(offered, "flux2-klein-4b") {
		t.Fatalf("offered %v, want %s and no set that is not held", offered, held)
	}
	states, _, _, _, _ := routes.Residency(false)
	if len(states) != 1 || states[0].Installed != 1 {
		t.Fatalf("host states %+v", states)
	}
	if decision, _ := routes.Route(router.Request{Model: notHeld, Profile: router.ProfileImage}); decision.Verdict != router.NotOnDisk {
		t.Fatalf("route to a set that is not held: %s %s", decision.Verdict, decision.Why)
	}
}
