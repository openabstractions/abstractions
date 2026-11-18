package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// A package root written from its archive keeps the provider program
// runnable where the file system keeps an executable bit, as on Linux and
// macOS, and leaves the other files plain.
func TestAWrittenRootKeepsItsProviderRunnable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("not run on Windows: its file system keeps no executable bit")
	}
	program := "invented-provider"
	facet := registration.ProviderFacet{Name: "invented", Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: "invented",
		Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
		Resources: []string{}, Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{},
		Engines: []registration.EngineFact{}, Recipes: []registration.ModelRecipe{}}
	spec := registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	template, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(template)
	if err != nil {
		t.Fatal(err)
	}
	m.Name, m.Version = "invented", "1"
	manifest := engine.Encode(m)
	archive := filepath.Join(t.TempDir(), "invented-1.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(out)
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{enginePackageManifest, manifest, 0o644},
		{packageDeclarationFile, registration.EncodeRegistrationSpec(&spec), 0o644},
		{program, []byte("#!/bin/sh\n"), 0o755},
	} {
		h := &zip.FileHeader{Name: f.name, Method: zip.Deflate}
		h.SetMode(f.mode)
		entry, err := w.CreateHeader(h)
		if err == nil {
			_, err = entry.Write(f.data)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	var entry engineCatalogEntry
	entry.Name, entry.Version, entry.Publisher, entry.ManifestSHA256 = "invented", "1", m.Publisher, sumOf(manifest)
	entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256 = filepath.Base(archive), int64(len(raw)), sumOf(raw)
	dir, err := writePackageRoot(entry, archive, filepath.Join(t.TempDir(), "roots"))
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, program)); err != nil || info.Mode().Perm()&0o100 == 0 {
		t.Fatalf("the provider program is not runnable: %v %v", info.Mode(), err)
	}
	if info, err := os.Stat(filepath.Join(dir, enginePackageManifest)); err != nil || info.Mode().Perm()&0o111 != 0 {
		t.Fatalf("the manifest is executable: %v %v", info.Mode(), err)
	}
}
