package main

import (
	"os"
	"path/filepath"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// fixtureOffer is one offer of a fixture engine package.
func fixtureOffer(model, engine, digest string) registration.ModelOffer {
	return registration.ModelOffer{Model: model, Engine: engine, Modalities: []string{router.ProfileImage},
		Files: []registration.OfferFile{{Role: "weights", Artifact: request.Artifact{Digest: digest, Size: 1}}}}
}

// Two engine packages the core has no code for each get recipes from their
// own offers, attached only to the declaration whose program is that
// package's installed provider program. Package A's offer never reaches
// provider B, an offer whose engine the package does not list gives no
// recipe, and a copy of A's program outside the tools folder gets none.
func TestOfferRecipesForAnyPackage(t *testing.T) {
	tools := installedPerMachine(t)
	programA := oaProgramFiles([]string{"pytorchd"})[0]
	programB := oaProgramFiles([]string{"lemonaded"})[0]
	for _, name := range []string{programA, programB} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	savedPrograms, savedSets, savedEngines := enginePackagePrograms, packageSets, packageEngineIDs
	t.Cleanup(func() { enginePackagePrograms, packageSets, packageEngineIDs = savedPrograms, savedSets, savedEngines })
	enginePackagePrograms = func() map[string]string { return map[string]string{"fixture-a": programA, "fixture-b": programB} }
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

	p := &runtimeProviders{installation: filepath.Join(tools, installationDeclarationsDir)}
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

	a := named(host(pytorchName, filepath.Join(tools, programA)))
	if len(a) != 1 || a["set-a"] != "sha256:aa" {
		t.Fatalf("package A's provider got %v, want only set-a", a)
	}
	b := named(host(product.Lemonade, filepath.Join(tools, programB)))
	if len(b) != 1 || b["set-b"] != "sha256:bb" {
		t.Fatalf("package B's provider got %v, want only set-b", b)
	}
	copied := filepath.Join(t.TempDir(), programA)
	if err := os.WriteFile(copied, []byte(programA), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := named(host(pytorchName, copied)); len(got) != 0 {
		t.Fatalf("a copy of package A's program outside the tools folder got %v", got)
	}
	if got := named(host(product.Lemonade, filepath.Join(tools, programA))); len(got) != 0 {
		t.Fatalf("a name package A's program does not ship got %v", got)
	}
}
