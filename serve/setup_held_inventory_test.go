package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

const heldFixtureStore = "setup-held"

// fixtureHeldInventory is a store holding one model file Setup's plan pins,
// hashed: its weights entry carries the digest and size dir/pin names, and
// the store's folder is dir, where the file lies.
type fixtureHeldInventory struct{ dir string }

func (f fixtureHeldInventory) Describe() (content.SourceDescription, error) {
	stores := []content.Store{{Name: heldFixtureStore, Program: "fixture", Rule: "fixture", Locator: f.dir, Errors: []content.StoreError{},
		Placement: content.PlacementLocal, Present: true}}
	return content.SourceDescription{Outcome: content.SourceDescriptionOutcomeDescribed, Name: "fixture-held", Stores: stores,
		Schemes: []string{}, Capabilities: []string{}}, nil
}

func (f fixtureHeldInventory) Snapshot(string, int64) (content.SourcePage, error) {
	description, _ := f.Describe()
	pin, err := os.ReadFile(filepath.Join(f.dir, "pin"))
	if err != nil {
		return unavailableSourcePage(), nil
	}
	digest, sizeWord, _ := strings.Cut(strings.TrimSpace(string(pin)), " ")
	size, _ := strconv.ParseInt(sizeWord, 10, 64)
	manifest := content.Manifest{ID: "held-1", Addressing: content.AddressingName, Kind: modelDescriptor, Store: heldFixtureStore,
		Entries: []content.Entry{{Role: "weights", Digest: digest, Size: size, MediaType: "application/octet-stream", Evidence: content.EvidenceHashed,
			Locator: "model.gguf", Annotations: map[string]string{}}},
		Names:      []content.Name{{Scheme: heldFixtureStore, Name: "model.gguf"}},
		Descriptor: map[string]string{"format": "gguf", "family": "held-fixture"}}
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Stores: description.Stores,
		Manifests: []content.ManifestHolders{{Manifest: manifest, Holds: []content.Hold{}}}, Objects: []content.ObjectHolders{},
		Dangling: []content.Dangling{}, Changes: []content.SourceChange{}, Complete: true, Cursor: "1"}, nil
}

func (fixtureHeldInventory) Observe(string, int64, int64) (content.SourcePage, error) {
	return unavailableSourcePage(), nil
}

func (f fixtureHeldInventory) Verify(string) (content.SourcePage, error) { return f.Snapshot("", 1) }

func (fixtureHeldInventory) Remove(string) (content.RemoveResult, error) {
	return content.RemoveResult{Outcome: content.RemoveOutcomeUnsupported, Holders: []content.Holder{}}, nil
}

func (fixtureHeldInventory) Recheck(string, string) (content.SourcePage, error) {
	return fixtureInventory{}.Recheck("", "")
}
