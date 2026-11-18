package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// ggufFixtureStore holds one chat GGUF stored under its file digest, the way
// Setup and the journeys store a downloaded model.
const ggufFixtureStore = "jrn-chat"

// ggufFixtureDigest is the file's SHA-256, its file name; ggufFixtureID is
// the manifest id the inventory lists the object by.
var (
	ggufFixtureDigest = strings.Repeat("5a", 32)
	ggufFixtureID     = strings.Repeat("e7", 32)
	ggufFixtureFile   = ggufFixtureDigest + ".gguf"
)

// fixtureGGUFInventory is a source whose one present local store holds a
// chat GGUF named by its digest: the family read from the file name is the
// digest, and the manifest id is another hex string.
type fixtureGGUFInventory struct{}

func (fixtureGGUFInventory) Describe() (content.SourceDescription, error) {
	stores := []content.Store{{Name: ggufFixtureStore, Program: "fixture", Rule: "fixture", Errors: []content.StoreError{},
		Placement: content.PlacementLocal, Present: true}}
	return content.SourceDescription{Outcome: content.SourceDescriptionOutcomeDescribed, Name: "fixture-gguf", Stores: stores,
		Schemes: []string{}, Capabilities: []string{}}, nil
}

func (f fixtureGGUFInventory) Snapshot(string, int64) (content.SourcePage, error) {
	description, _ := f.Describe()
	manifest := content.Manifest{ID: ggufFixtureID, Addressing: content.AddressingName, Kind: modelDescriptor, Store: ggufFixtureStore,
		Entries: []content.Entry{{Role: "weights", Size: 4096, MediaType: "application/octet-stream", Evidence: content.EvidenceNone,
			Locator: ggufFixtureFile, Annotations: map[string]string{}}},
		Names:      []content.Name{{Scheme: ggufFixtureStore, Name: ggufFixtureFile}},
		Descriptor: map[string]string{"format": "gguf", "family": ggufFixtureDigest, "architecture": "qwen35moe", "size_label": "35B-A3B"}}
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Stores: description.Stores,
		Manifests: []content.ManifestHolders{{Manifest: manifest, Holds: []content.Hold{}}}, Objects: []content.ObjectHolders{},
		Dangling: []content.Dangling{}, Changes: []content.SourceChange{}, Complete: true, Cursor: "1"}, nil
}
func (fixtureGGUFInventory) Observe(string, int64, int64) (content.SourcePage, error) {
	return unavailableSourcePage(), nil
}
func (fixtureGGUFInventory) Verify(string) (content.SourcePage, error) {
	return unavailableSourcePage(), nil
}
func (fixtureGGUFInventory) Remove(string) (content.RemoveResult, error) {
	return content.RemoveResult{Outcome: content.RemoveOutcomeUnsupported, Holders: []content.Holder{}}, nil
}

// A GGUF a store keeps under its digest is discovered under the
// architecture and size label its header states.
func TestReconcileNamesADigestNamedDiscoveryPlainly(t *testing.T) {
	page, _ := fixtureGGUFInventory{}.Snapshot("", 0)
	composed := storageservice.ComposedInventory{Stores: page.Stores, Manifests: page.Manifests}
	complete, found := discoveredModels(composed, nil)
	got := names(reconcileHosted(nil, complete, found, nil, listedObjects(composed)))
	if want := []string{"qwen35moe-35B-A3B=" + ggufFixtureStore + "/" + ggufFixtureID}; !slices.Equal(got, want) {
		t.Fatalf("hosted %v, want %v", got, want)
	}
}

// keepPendingProgram answers Keep, as the person does, to the pending
// question about program: `models host` declares a model host program the
// person keeps before the runtime starts it or reconciles its models.
func keepPendingProgram(t *testing.T, options runtimeFlags, program string) {
	t.Helper()
	keepPendingProgramAt(t, options.endpoint, runtimeExpectation(t), program)
}

// keepPendingProgramAt is keepPendingProgram at the runtime at endpoint,
// whose server is expect.
func keepPendingProgramAt(t *testing.T, endpoint string, expect listen.ServerExpectation, program string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runtimeWait)
	defer cancel()
	operator, err := client.NewVerified(endpoint, expect).ResolveAsksOperator(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	var seen []string
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		page, err := operator.ListQuestionsContext(ctx, "", 64)
		if err != nil {
			t.Fatal(err)
		}
		seen = seen[:0]
		for _, r := range page.Records {
			seen = append(seen, fmt.Sprintf("%s %s %q %q", r.ID, r.Key, r.About, r.Option))
			if r.Option != "" || !slices.Contains(r.Options, "keep") || !strings.EqualFold(filepath.Clean(r.About), filepath.Clean(program)) {
				continue
			}
			decision, err := operator.AnswerQuestionIfPendingContext(ctx, r.ID, "keep")
			if err != nil || decision.Outcome.String() != "answered" {
				t.Fatalf("keep %s: %+v %v", r.ID, decision, err)
			}
			return
		}
	}
	t.Fatalf("no pending Keep question about %s: %v", program, seen)
}

func (fixtureGGUFInventory) Recheck(string, string) (content.SourcePage, error) {
	return fixtureInventory{}.Recheck("", "")
}
