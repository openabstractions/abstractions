package main

import (
	"path/filepath"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
)

// fixtureOffer is one offer of a fixture engine package.
func fixtureOffer(model, engine, digest string) registration.ModelOffer {
	return registration.ModelOffer{Model: model, Engine: engine, Modalities: []string{router.ProfileImage},
		Files: []registration.OfferFile{{Role: "weights", Artifact: request.Artifact{Digest: digest, Size: 1}}}}
}

// Two engine packages the core has no code for each get recipes from their
// own offers, attached only to the declaration whose program is the
// program of the installed package root that lists the offer's engine ID.
// Package A's offer never reaches provider B, an offer whose engine the
// package does not list gives no recipe, a copy of A's program outside
// the package root gets none, and neither does another name.
func TestOfferRecipesForAnyPackage(t *testing.T) {
	p := &runtimeProviders{}
	tools, signed := packageFixture(t, p)
	self := testProgram(t)
	programA := placePackage(t, tools, "fixture-a", self, packageDeclaration("chat-a", "a-provider.exe"))
	programB := placePackage(t, tools, "fixture-b", self, packageDeclaration("chat-b", "b-provider.exe"))
	*signed = append(*signed, programA, programB)
	savedSets, savedEngines, savedRoot, savedCatalog := packageSets, packageEngineIDs, packageRootEngineIDs, catalogPackageForEngine
	t.Cleanup(func() {
		packageSets, packageEngineIDs, packageRootEngineIDs, catalogPackageForEngine = savedSets, savedEngines, savedRoot, savedCatalog
	})
	packageRootEngineIDs = func(root string) []string {
		return map[string][]string{"fixture-a": {"engine-a"}, "fixture-b": {"engine-b"}}[filepath.Base(root)]
	}
	catalogPackageForEngine = func(engineID string) (string, bool) {
		id, ok := map[string]string{"engine-a": "fixture-a", "engine-b": "fixture-b"}[engineID]
		return id, ok
	}
	packageSets = func(id string) []registration.ModelOffer {
		switch id {
		case "fixture-a":
			return []registration.ModelOffer{fixtureOffer("set-a", "engine-a", "sha256:aa"),
				fixtureOffer("set-unlisted", "engine-other", "sha256:cc")}
		case "fixture-b":
			return []registration.ModelOffer{fixtureOffer("set-b", "engine-b", "sha256:bb")}
		}
		return nil
	}
	packageEngineIDs = func(id string) []string {
		return map[string][]string{"fixture-a": {"engine-a"}, "fixture-b": {"engine-b"}}[id]
	}

	models := []string{"image:set-a", "image:set-b", "image:set-unlisted"}
	host := func(name, program string) *router.Host {
		t.Helper()
		file := providerFile{Declaration: providerDeclaration{Name: name, Program: program}}
		h, err := router.NewNative(name, "fixture", listen.ServerExpectation{}, models, []string{router.ProfileImage})
		if err != nil {
			t.Fatal(err)
		}
		if id, ok := p.offerPackage(t.Context(), file); ok {
			projectOfferRecipes(h, id, models, []string{router.ProfileImage})
		}
		return h
	}
	named := func(h *router.Host) map[string]string {
		out := map[string]string{}
		for _, object := range h.EngineObjects {
			out[object.Name] = object.Digest
		}
		return out
	}

	a := named(host("chat-a", programA))
	if len(a) != 1 || a["set-a"] != "sha256:aa" {
		t.Fatalf("package A's provider got %v, want only set-a", a)
	}
	b := named(host("chat-b", programB))
	if len(b) != 1 || b["set-b"] != "sha256:bb" {
		t.Fatalf("package B's provider got %v, want only set-b", b)
	}
	copied := filepath.Join(t.TempDir(), "a-provider.exe")
	copyProgram(t, programA, copied)
	if got := named(host("chat-a", copied)); len(got) != 0 {
		t.Fatalf("a copy of package A's program outside its package root got %v", got)
	}
	if got := named(host("chat-b", programA)); len(got) != 0 {
		t.Fatalf("a name package A does not declare got %v", got)
	}
}
