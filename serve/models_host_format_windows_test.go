package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

type formatLister struct{ page content.InventoryPage }

func (l formatLister) ListStore(string, string, int64) (content.InventoryPage, error) {
	return l.page, nil
}

// An added object whose name and descriptor state no format takes the one
// its weights file's leading bytes state. Bytes that state none leave the
// format unknown, and models host says the file's format isn't recognised.
func TestAnAddedObjectsFormatComesFromItsLeadingBytes(t *testing.T) {
	root := t.TempDir()
	header := []byte(`{"__metadata__":{"format":"pt"}}`)
	files := map[string][]byte{
		"blob-g": append([]byte("GGUF"), make([]byte, 60)...),
		"blob-s": append(binary.LittleEndian.AppendUint64(nil, uint64(len(header))), header...),
		"blob-x": []byte("these bytes are no model file"),
	}
	var manifests []content.ManifestHolders
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(root, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
		manifests = append(manifests, content.ManifestHolders{Manifest: content.Manifest{ID: "sha256:" + name, Store: "s", Kind: modelDescriptor,
			Entries: []content.Entry{{Role: "weights", Locator: name, Size: int64(len(b))}}}})
	}
	page := content.InventoryPage{Outcome: content.InventoryOutcomePage, Complete: true, Manifests: manifests,
		Stores: []content.Store{{Name: "s", Locator: root, Present: true, Placement: content.PlacementLocal}}}
	inventory := func(context.Context) (storeLister, error) { return formatLister{page}, nil }
	for name, want := range map[string]string{"blob-g": "gguf", "blob-s": "safetensors", "blob-x": ""} {
		if got := addedObjectFormat(t.Context(), inventory, "s", "sha256:"+name); got != want {
			t.Fatalf("%s: %q, want %q", name, got, want)
		}
	}
	var diagnostics bytes.Buffer
	err := hostInPackage(t.Context(), &replaceRecorder{}, []registration.Registration{installedTemplatePackage(t)}, packageHostRequest{command: "models host", name: "x", store: "s", object: "sha256:blob-x"}, io.Discard, &diagnostics)
	if err == nil || !strings.Contains(diagnostics.String(), "The format of s/sha256:blob-x isn't recognised.") || strings.Contains(diagnostics.String(), "No installed engine package") {
		t.Fatalf("unknown bytes: %v %s", err, diagnostics.String())
	}
}

// installedTemplatePackage is an installed registration of a package made
// from the engine template, its manifest beside its program.
func installedTemplatePackage(t *testing.T) registration.Registration {
	t.Helper()
	root := filepath.Join(t.TempDir(), enginePackagesDir, "engine-template")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	template, err := os.ReadFile(filepath.Join("..", "adopters", "engine-template", "manifest", enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), template, 0o600); err != nil {
		t.Fatal(err)
	}
	return registration.Registration{Source: registration.SourceInstallation, Spec: registration.RegistrationSpec{
		Program: filepath.Join(root, "engine-template.exe"),
		Providers: []registration.ProviderFacet{{Name: "engine-template", Services: []string{"abstraction.inference/chat@3"},
			Engines: []registration.EngineFact{{ID: "engine-template", Name: "Engine Template"}}}}}}
}
