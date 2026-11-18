package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// offerDigests makes digests the only ones an offer names for one test,
// each as a weights file.
func offerDigests(t *testing.T, digests ...string) {
	t.Helper()
	previous := personOfferedDigests
	personOfferedDigests = func(context.Context) map[string]string {
		out := map[string]string{}
		for _, d := range digests {
			out[d] = "weights.gguf"
		}
		return out
	}
	t.Cleanup(func() { personOfferedDigests = previous })
}

// A held file of a recorded offer is listed on the Storage page while no
// engine package that offers it is installed; a hashed file no offer names
// is not listed; a record with no digest is listed.
func TestStoragePageListsOfferedFilesOnly(t *testing.T) {
	var recorded string
	for digest, name := range product.RecordedOfferDigests() {
		if strings.HasSuffix(name, ".safetensors") || strings.HasSuffix(name, ".gguf") {
			recorded = digest
			break
		}
	}
	if recorded == "" {
		t.Fatal("the core records no offer")
	}
	stranger := "sha256:9999999999999999999999999999999999999999999999999999999999999999"
	file := func(store, locator, digest string) content.ManifestHolders {
		return content.ManifestHolders{Manifest: content.Manifest{Store: store, Names: []content.Name{{Name: locator}},
			Entries: []content.Entry{{Locator: locator, Size: 2_000_000_000, Digest: digest, Evidence: content.EvidenceHashed}}}}
	}
	inventory := &storageInventoryFixture{pages: []content.InventoryPage{{Outcome: content.InventoryOutcomePage, Complete: true,
		Manifests: []content.ManifestHolders{file("oa-picture", "offered", recorded), file("hf", "stranger", stranger), file("hf", "plain", "")}}}}
	view, err := readStorageInventory(context.Background(), inventory)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range view.Large {
		names = append(names, item.Name)
	}
	if len(names) != 2 || !slices.Contains(names, "offered") || !slices.Contains(names, "plain") {
		t.Fatalf("the Storage page lists %v, want offered and plain", names)
	}
}

// A held tokenizer file an offer names gets no row; the set's weights
// file beside it does.
func TestStoragePageListsWeightsOfAnOfferedSet(t *testing.T) {
	weights := "sha256:" + strings.Repeat("a1", 32)
	tokenizer := "sha256:" + strings.Repeat("b2", 32)
	previous := personOfferedDigests
	personOfferedDigests = func(context.Context) map[string]string {
		return map[string]string{weights: "flux-2-klein-4b.safetensors", tokenizer: "tokenizer.json"}
	}
	t.Cleanup(func() { personOfferedDigests = previous })
	object := func(digest string) content.ObjectHolders {
		return content.ObjectHolders{Store: "oa-picture", Object: content.Object{Locator: "oa-picture/" + digest, Size: 2_000_000_000, Digest: digest, Evidence: content.EvidenceHashed}}
	}
	inventory := &storageInventoryFixture{pages: []content.InventoryPage{{Outcome: content.InventoryOutcomePage, Complete: true,
		Objects: []content.ObjectHolders{object(weights), object(tokenizer)}}}}
	view, err := readStorageInventory(context.Background(), inventory)
	if err != nil {
		t.Fatal(err)
	}
	if len(view.Large) != 1 || view.Unclassified != 2_000_000_000 {
		t.Fatalf("the Storage page lists %+v, want the weights file only", view)
	}
}

// A record whose store named a digest without hashing the file is listed
// as today, and a hashed weights file in one of OpenAbstractions' own
// stores is listed while no offer names it. A hashed file in another
// store that no offer names stays hidden.
func TestStoragePageListsUnverifiedAndOwnStoreFiles(t *testing.T) {
	offerDigests(t)
	digest := func(b string) string { return "sha256:" + strings.Repeat(b, 64) }
	file := func(store, locator, d string, evidence content.Evidence) content.ManifestHolders {
		return content.ManifestHolders{Manifest: content.Manifest{Store: store, Names: []content.Name{{Name: locator}},
			Entries: []content.Entry{{Locator: locator, Size: 2_000_000_000, Digest: d, Evidence: evidence}}}}
	}
	inventory := &storageInventoryFixture{pages: []content.InventoryPage{{Outcome: content.InventoryOutcomePage, Complete: true,
		Manifests: []content.ManifestHolders{
			file("hf", "named.gguf", digest("1"), content.EvidenceNamed),
			file("oa-models", "Qwen-held.gguf", digest("2"), content.EvidenceHashed),
			file("hf", "foreign.gguf", digest("3"), content.EvidenceHashed),
		}}}}
	view, err := readStorageInventory(context.Background(), inventory)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, item := range view.Large {
		names = append(names, item.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"Qwen-held.gguf", "named.gguf"}) {
		t.Fatalf("the Storage page lists %v, want Qwen-held.gguf and named.gguf", names)
	}
}
