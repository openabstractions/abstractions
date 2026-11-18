package main

import (
	"context"
	"slices"
	"testing"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

type modelHostFormatsInventory []content.ManifestHolders

func (list modelHostFormatsInventory) ListStorePages(string, int64) func(func(content.InventoryPage, error) bool) {
	return fakeInventoryPages(func(string) (content.InventoryPage, error) {
		return content.InventoryPage{Outcome: content.InventoryOutcomePage, Complete: true, Manifests: list}, nil
	})
}

// Setup's list of chat models on this PC holds the formats installed
// engine packages read, and GGUF alone while no installed package is known.
func TestSetupListsTheFormatsInstalledPackagesRead(t *testing.T) {
	held := func(id, format string) content.ManifestHolders {
		return content.ManifestHolders{Manifest: content.Manifest{ID: id, Store: "models", Kind: "abstraction.model/descriptor@1",
			Descriptor: map[string]string{"format": format, "family": id},
			Entries:    []content.Entry{{Role: "weights", Locator: id, Size: 10}}}}
	}
	p := &servicePanel{
		modelHostInventory: modelHostFormatsInventory{held("qwen-gguf", "gguf"), held("qwen-st", "safetensors"), held("phi-onnx", "onnx")},
		modelHostOA:        func(context.Context, ...string) ([]byte, error) { return []byte("[]"), nil },
	}
	saved := modelHostPackageFormats
	t.Cleanup(func() { modelHostPackageFormats = saved })
	listed := func() []string {
		models, err := p.modelHostModels(t.Context(), setup.ModelHostChatRoot{Store: "models"})
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, m := range models {
			ids = append(ids, m.ID)
		}
		return ids
	}
	modelHostPackageFormats = func() []string { return nil }
	if got := listed(); !slices.Equal(got, []string{"qwen-gguf"}) {
		t.Fatalf("with no installed package known: %v", got)
	}
	modelHostPackageFormats = func() []string { return []string{"safetensors"} }
	if got := listed(); !slices.Equal(got, []string{"qwen-st"}) {
		t.Fatalf("with a package that reads safetensors: %v", got)
	}
}
