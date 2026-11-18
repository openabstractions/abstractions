package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// Provider kit INF-MP16: one reading of the links in other programs'
// folders serves the checks of a removal pass, and every pass starts it
// afresh: a junction made into OA's folder after an earlier reading is seen
// by the next pass, and the runtime's settle loop starts each pass so.
func TestLinkReadingStartsAfreshEachRemovalPass(t *testing.T) {
	oa := t.TempDir()
	plain := filepath.Join(oa, "model.safetensors")
	if err := os.WriteFile(plain, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := t.TempDir()
	v := pathReaderViewOf(composedStore("lmstudio", "lmstudio", store))
	links := &linkCache{}
	// oa is OA's own folder here, so only the links in the store decide.
	r := pathReaders{jobs: oa, view: func() (pathReaderView, error) { return v, v.err }, links: links, logf: t.Logf}
	if r.reads(plain) {
		t.Fatal("a file no program reads counted as read")
	}
	junction(t, filepath.Join(store, "imported"), oa)
	if r.reads(plain) {
		t.Fatal("the reading of the pass was not kept")
	}
	links.reset()
	if !r.reads(plain) {
		t.Fatal("a junction made before the pass went unseen")
	}

	catalogue, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: t.Context(), Dir: filepath.Join(t.TempDir(), "catalogue"), Logf: t.Logf})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	passes := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		settleCatalogue(ctx, catalogue, catalogueSettleSources{}, t.Logf, func() func() { passes++; cancel(); return func() {} })
	}()
	<-done
	if passes != 1 {
		t.Fatalf("%d passes started", passes)
	}
}

// composedStore is a composition of one present local store at root.
func composedStore(name, program, root string) storageservice.ComposedInventory {
	return storageservice.ComposedInventory{Stores: []content.Store{{Name: name, Program: program, Locator: root,
		Placement: content.PlacementLocal, Present: true}}}
}
