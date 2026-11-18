package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

func TestProviderEngineGuideProjectsAcceptedFacts(t *testing.T) {
	facet := &registration.ProviderFacet{Engines: []registration.EngineFact{{ID: "chosen", Name: "Producer engine", Version: "v2"}},
		Recipes: []registration.ModelRecipe{{Model: "literal:model", Engine: "chosen", Modalities: []string{"image"},
			Objects: []registration.RecipeObject{{Role: "weights", Store: "store", Object: "opaque/object"},
				{Role: "companion", Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}}}}
	file := providerFile{Generation: "one", ProviderFacet: facet}
	host := &router.Host{Name: "arbitrary-provider"}
	setProviderEngineGuide(host, file)
	if len(host.Engines) != 1 || host.Engines[0].Name != "Producer engine" || host.Engines[0].Version != "v2" || host.Engines[0].Source != engineSource(file.bindingID()) {
		t.Fatalf("engine assertion/provenance lost: %+v", host.Engines)
	}
	if len(host.EngineObjects) != 2 || host.EngineObjects[0].Store != "store" || host.EngineObjects[0].Object != "opaque/object" || host.EngineObjects[1].Digest != facet.Recipes[0].Objects[1].Digest {
		t.Fatalf("required object identities lost: %+v", host.EngineObjects)
	}
	for _, object := range host.EngineObjects {
		association := object.Engines[0]
		if association.Source != engineSource(file.bindingID()) || association.Host != host.Name || association.Model != "literal:model" || association.Engine != "chosen" || association.Role != object.Role {
			t.Fatalf("association changed: %+v", association)
		}
	}
	facet.Recipes[0].Modalities[0] = "mutated"
	if host.EngineObjects[0].Engines[0].Profiles[0] != "image" {
		t.Fatal("projection aliases producer modality slice")
	}
}

// Ruling 2026-11-28 B, amendment: the runtime starts a real provider program
// under its supervisor and shows on each declared engine the binding the
// provider's last description states. A changed description changes the
// router Engine at the next supervision reading, and a stated binding for an
// engine the registration does not declare is left out.
func TestEngineBindingFollowsTheProvidersDescription(t *testing.T) {
	name := fmt.Sprintf("engine-%d", time.Now().UnixNano()%1_000_000_000)
	// The runtime trusts the provider it reaches by its program, which a
	// stream endpoint on macOS never proves (backlog
	// macos-socket-identity-proven-only-at-pid).
	skipWithoutProgramProof(t, listen.Endpoint(name))
	program := copyTestBinary(t, "oa-engine-binding-provider")
	dir := t.TempDir()
	state := func(engines ...router.Engine) {
		raw, err := json.Marshal(engines)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fixtureEngineBindings), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	state(router.Engine{ID: "chosen", Binding: "loopback", BindingReason: "the first reason"},
		router.Engine{ID: "undeclared", Binding: "loopback", BindingReason: "no engine fact names it"})
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{principal: principal, dir: filepath.Join(t.TempDir(), providersDir), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), mediated: map[string]mediatedProvider{},
		timing: providerTiming{probeWaiting: 100 * time.Millisecond, probeReady: 200 * time.Millisecond, backoffFirst: time.Hour, backoffMax: time.Hour,
			stable: time.Minute, probeBudget: 5 * time.Second, inventoryBudget: time.Second}}
	f := providerFile{Declaration: providerDeclaration{Name: name, Program: program, Endpoint: name, Transport: transportNative,
		Contracts: []string{inference.Contract}, Models: []string{"fixture-model"},
		Arguments:  []string{providerFixtureArg, "chat", providerEndpointToken, dir},
		Activation: wire.ActivationOnDemand.String()},
		ProviderFacet: &registration.ProviderFacet{Engines: []registration.EngineFact{{ID: "chosen", Name: "Chosen engine"}, {ID: "silent", Name: "Silent engine"}}}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[name] = s
	s.start()
	s.activate()
	defer s.halt()
	engines := func() []router.Engine {
		for _, h := range p.nativeInferenceHosts() {
			if h.Name == name {
				return h.Engines
			}
		}
		return nil
	}
	shows := func(reason string) bool {
		e := engines()
		ok := len(e) == 2 && e[0].ID == "chosen" && e[0].Binding == "loopback" && e[0].BindingReason == reason &&
			e[1].ID == "silent" && e[1].Binding == "" && e[1].BindingReason == ""
		if !ok {
			st := s.state()
			t.Logf("engines %+v; provider %s %q, described %+v", e, st.Readiness, st.Why, st.Described)
		}
		return ok
	}
	eventually(t, 30*time.Second, "the described binding on the engine", func() bool { return shows("the first reason") })
	if slices.ContainsFunc(engines(), func(e router.Engine) bool { return e.ID == "undeclared" }) {
		t.Fatalf("an undeclared engine was shown: %+v", engines())
	}
	state(router.Engine{ID: "chosen", Binding: "loopback", BindingReason: "the changed reason"})
	eventually(t, 30*time.Second, "the changed description on the engine", func() bool { return shows("the changed reason") })
}

func TestProviderEngineGuideRequiresHashedWholeRecipe(t *testing.T) {
	const main = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const companion = "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	for _, evidence := range []content.Evidence{content.EvidenceNamed, content.EvidenceForeign, content.EvidenceHashed} {
		for _, complete := range []bool{false, true} {
			facet := &registration.ProviderFacet{Engines: []registration.EngineFact{{ID: "e", Name: "Engine"}},
				Recipes: []registration.ModelRecipe{{Model: "picture", Engine: "e", Modalities: []string{"image"},
					Objects: []registration.RecipeObject{{Role: "main", Digest: main}, {Role: "encoder", Digest: companion}}}}}
			host := router.OpenAICompatible("arbitrary", "inert", "/v1", []string{"picture"})
			host.Profiles = []string{"image"}
			setProviderEngineGuide(host, providerFile{ProviderFacet: facet})
			manifest := content.Manifest{ID: "recipe", Store: "source", Kind: modelDescriptor, Names: []content.Name{{Name: "picture"}}, Descriptor: map[string]string{"family": "picture"},
				Entries: []content.Entry{{Digest: main, Role: "main", Evidence: content.EvidenceHashed}}}
			if complete {
				manifest.Entries = append(manifest.Entries, content.Entry{Digest: companion, Role: "encoder", Evidence: evidence})
			}
			r := router.New(host)
			r.SetHeld(heldObjects(storageservice.ComposedInventory{Manifests: []content.ManifestHolders{{Manifest: manifest}}}))
			families, _ := r.Models(true)
			count := 0
			for _, family := range families {
				for _, object := range family.Objects {
					count++
					if (len(object.Engines) > 0) != (complete && evidence == content.EvidenceHashed) {
						t.Fatalf("complete=%v evidence=%s association: %+v", complete, evidence, object)
					}
				}
			}
			want := 1
			if complete {
				want++
			}
			if count != want {
				t.Fatalf("required recipe objects lost: got %d, want %d", count, want)
			}
		}
	}
}

func TestProviderEngineGuideKeepsUnknownAssociationsUnknown(t *testing.T) {
	for _, file := range []providerFile{{}, {ProviderFacet: &registration.ProviderFacet{}},
		{Declaration: providerDeclaration{Name: "modelhost", Arguments: []string{"serve", "--engine", "path", "--model", "m=s/o"}}}} {
		host := &router.Host{Name: "any"}
		setProviderEngineGuide(host, file)
		if len(host.Engines) != 0 || len(host.EngineObjects) != 0 {
			t.Fatalf("inferred an undeclared association: %+v", host)
		}
	}
}
