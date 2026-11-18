package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// The job service's collection asks the packer whether a result is held:
// the catalogue's plain file of a model is, under its own name or another;
// a file the catalogue never recorded is not; and before the catalogue
// opens every result is.
func TestRuntimePackingHoldsTheCataloguesPlainFile(t *testing.T) {
	p := newRuntimePacking(t.Logf)
	results := filepath.Join(t.TempDir(), "results")
	if err := os.MkdirAll(results, 0o700); err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(results, "model-operation")
	other := filepath.Join(results, "other-operation")
	bytes := []byte("GGUF model bytes for the catalogue")
	for _, name := range []string{model, other} {
		if err := os.WriteFile(name, bytes, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if !p.resultHeld(model) {
		t.Fatal("a result was free before the catalogue opened")
	}
	catalogue, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: t.Context(), Dir: filepath.Join(t.TempDir(), "catalogue")})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bytes)
	if err := catalogue.RecordPathRead(model, "sha256:"+hex.EncodeToString(sum[:]), int64(len(bytes))); err != nil {
		t.Fatal(err)
	}
	p.store.Store(&packageStore{catalogue: catalogue})
	if !p.resultHeld(model) {
		t.Fatal("the catalogue's plain file was free")
	}
	if p.resultHeld(other) {
		t.Fatal("a file the catalogue never recorded was held")
	}
	staged := filepath.Join(t.TempDir(), "staged.gguf")
	if err := os.Link(model, staged); err != nil {
		t.Skip("hard links unavailable:", err)
	}
	if !p.resultHeld(staged) {
		t.Fatal("another name of the catalogue's plain file was free")
	}
}
