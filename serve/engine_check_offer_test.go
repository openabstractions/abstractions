package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// Two files of one offer with the same name from different folders get one
// link each, the second as 2-<name>, and the store pins each by its own
// SHA-256. The words that name them leave the provider's words.
func TestEngineCheckLinksTwoFilesOfOneNameApart(t *testing.T) {
	scratch := t.TempDir()
	var words []string
	var files []registration.OfferFile
	chosen := map[string]string{}
	for i, role := range []string{"diffusion_model", "vae"} {
		dir := filepath.Join(t.TempDir(), role)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "model.safetensors")
		body := []byte(fmt.Sprintf("weights %d", i))
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		digest := "sha256:" + hex.EncodeToString(sum[:])
		files = append(files, registration.OfferFile{Role: role, Name: "model.safetensors",
			Artifact: request.Artifact{Digest: digest, Size: int64(len(body))}})
		chosen[digest] = path
		words = append(words, path)
	}
	r := &rootCheck{engineCheck: &engineCheck{scratch: scratch, rootWords: append(words, "--steps", "1"), diagnostics: io.Discard}}
	held, err := r.holdOffer(registration.ModelOffer{Model: "m", Engine: "e", Modalities: []string{"image"}, Files: files}, chosen)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(held.words, []string{"--steps", "1"}) {
		t.Errorf("the provider's words: %q", held.words)
	}
	entries, err := os.ReadDir(filepath.Join(scratch, engineCheckOfferFolder))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"2-model.safetensors", "model.safetensors"}) {
		t.Fatalf("the offer folder holds %q", names)
	}
	config, err := source.LoadConfig(held.config)
	if err != nil || len(config.ExtraRoots) != 1 {
		t.Fatalf("the store configuration: %+v %v", config, err)
	}
	pins := config.ExtraRoots[0].Files
	for i, want := range []string{"model.safetensors", "2-model.safetensors"} {
		if i >= len(pins) || pins[i].Path != want || "sha256:"+pins[i].SHA256 != files[i].Artifact.Digest {
			t.Errorf("pin %d: %+v, want %s by %s", i, pins, want, files[i].Artifact.Digest)
		}
	}
}

// The check's picture store listens at an endpoint of its own, apart from
// the person's oa_setup_picture and from every other check's.
func TestEngineCheckPictureStoreHasAnEndpointOfItsOwn(t *testing.T) {
	a := engineCheckPictureEndpoint(filepath.Join("x", "0123456789abcdef0123"))
	b := engineCheckPictureEndpoint(filepath.Join("x", "fedcba98765432100123"))
	if a != "oa_check_picture_0123456789" || a == b || !providerEndpoint.MatchString(a) {
		t.Fatalf("endpoints %q and %q", a, b)
	}
}

// A provider endpoint the package's words name is left to the check's
// runtime, which keys the address by the check's own state folder.
func TestEngineCheckLeavesTheProvidersEndpointToItsRuntime(t *testing.T) {
	got := checkEndpointWords([]string{"serve", "--endpoint", "modelhost-media", "--endpoint=modelhost-media", "--endpoint", "other"}, "modelhost-media")
	want := []string{"serve", "--endpoint", providerEndpointToken, "--endpoint", providerEndpointToken, "--endpoint", "other"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}

// The held-offer pass of engine check's runtime reads only the root whose
// declaration names the program: the nearest declaration.json above the
// program that names another program gives nothing.
func TestByPathOffersComeFromTheRootThatNamesTheProgram(t *testing.T) {
	manifest, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	program := filepath.Join(root, "bin", "provider.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("program"), 0o700); err != nil {
		t.Fatal(err)
	}
	declare := func(named string) {
		t.Helper()
		spec := registration.EncodeRegistrationSpec(&registration.RegistrationSpec{Program: named, Providers: []registration.ProviderFacet{{Name: "f", Endpoint: "f",
			Services: []string{"abstraction.inference/image@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand, Resources: []string{},
			Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{}, Engines: []registration.EngineFact{{ID: "e", Name: "E"}},
			Recipes: []registration.ModelRecipe{}}}, Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}})
		for name, body := range map[string][]byte{packageDeclarationFile: spec, enginePackageManifest: manifest, packageOffersFile: []byte(`{"offers":[]}`)} {
			if err := os.WriteFile(filepath.Join(root, name), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	declare("other.exe")
	if m, _, engines := byPathPackageOffers(program); m != nil || engines != nil {
		t.Fatalf("a root that names another program gave %+v %+v", m, engines)
	}
	declare("bin/provider.exe")
	if m, _, engines := byPathPackageOffers(program); m == nil || len(engines["f"]) != 1 {
		t.Fatalf("the root that names the program gave %+v %+v", m, engines)
	}
}
