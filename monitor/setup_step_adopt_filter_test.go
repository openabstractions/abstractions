package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// hashedHubSource is inventoryd's Hugging Face store holding the coding
// model as a plain file in a snapshot folder (no blobs/, so the store names
// no digest) after LS-13 hashed it on request: its one weights entry carries
// the recorded SHA-256 with hashed evidence.
type hashedHubSource struct {
	root, repository, locator string
	digest                    string
	size                      int64
}

func (s hashedHubSource) page() content.SourcePage {
	manifest := content.Manifest{ID: "hf-qwen3.6-coding", Addressing: content.AddressingName, Kind: "abstraction.model/descriptor@1",
		Store: "huggingface", Names: []content.Name{{Scheme: "hf", Name: s.repository}},
		Entries: []content.Entry{{Role: "weights", Digest: s.digest, Size: s.size, MediaType: "application/octet-stream",
			Evidence: content.EvidenceHashed, Locator: s.locator}}}
	return content.SourcePage{Outcome: content.SourcePageOutcomePage, Complete: true,
		Stores: []content.Store{{Name: "huggingface", Program: "huggingface", Locator: s.root, Rule: "default location ~/.cache/huggingface/hub",
			Present: true, Errors: []content.StoreError{}, Placement: content.PlacementLocal}},
		Manifests: []content.ManifestHolders{{Manifest: manifest, Holds: []content.Hold{}}},
		Objects:   []content.ObjectHolders{}, Dangling: []content.Dangling{}, Changes: []content.SourceChange{}}
}

func (s hashedHubSource) Snapshot(string, int64) (content.SourcePage, error) { return s.page(), nil }
func (s hashedHubSource) Verify(string) (content.SourcePage, error)          { return s.page(), nil }

// serveInventory runs the storage service's composed inventory@1 and
// operator@1 over source on a private endpoint, with read deciding each
// inventory@1 record's digest, and returns the inventory@1 client and the
// operator@1 client Setup resolves.
func serveInventory(t *testing.T, source storageservice.InventorySourceReader, read storageservice.Policy) (stepInventoryAt, stepInventoryAt) {
	t.Helper()
	if runtime.GOOS == "darwin" {
		t.Skip("current Program proof limitation")
	}
	dir := privatetest.Dir(t)
	endpoint := fixtureEndpoint(t, "setup-inventory")
	host, err := storageservice.Listen(endpoint, storage.NewForeignStore("fixture", dir, ""), read)
	if err != nil {
		t.Fatal(err)
	}
	gate := func(context.Context, *identity.Peer, string) error { return nil }
	sources := func(context.Context) []storageservice.DesignatedSource {
		return []storageservice.DesignatedSource{{Program: "inventoryd", Stores: []string{"huggingface"}, Reader: source}}
	}
	if err := host.EnableInventory(gate, sources); err != nil {
		t.Fatal(err)
	}
	if err := host.EnableOperator(gate); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		//unchecked: the test is ending; Serve's own result is checked below
		host.Close()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("the storage service did not drain")
		}
	})
	transport := listen.FrameClient{Endpoint: endpoint}.WithDefaults(30*time.Second, 1<<20)
	return func(ctx context.Context) stepInventory { return content.NewInventoryClient(transport).WithContext(ctx) },
		func(ctx context.Context) stepInventory { return content.NewStorageOperatorClient(transport).WithContext(ctx) }
}

// readDigests is a content.read decision on exactly these digests.
func readDigests(digests []string) storageservice.Policy {
	return func(_ context.Context, _ *identity.Peer, digest string) error {
		if slices.Contains(digests, digest) {
			return nil
		}
		return errors.New("content.read not granted")
	}
}

// Setup finds the owner's hashed plain-file copy of the coding model
// through operator@1, which filters no record by digest, while the Panel
// holds content.read on no digest. inventory@1 hides the same record from a
// reader without content.read on it.
func TestSetupFindsAHashedHubCopyThroughTheOperator(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	plan := setup.CodingModelPlan()
	pin := plan.Assets[0].Download
	root := filepath.Join(privatetest.Dir(t), "hub")
	folder := "models--" + strings.ReplaceAll(plan.Repository, "/", "--")
	source := hashedHubSource{root: root, repository: plan.Repository, digest: "sha256:" + pin.SHA256, size: pin.Bytes,
		locator: folder + "/snapshots/" + plan.Revision + "/" + plan.Assets[0].Path}

	inventory, operator := serveInventory(t, source, readDigests(nil))
	lookup, err := stepFindPinned(ctx, plan, operator)
	if err != nil || lookup.Local == nil || *lookup.Local != (setup.StepLocal{Store: "huggingface", Object: "hf-qwen3.6-coding"}) {
		t.Fatalf("lookup through operator@1 = %+v, %v", lookup, err)
	}

	hidden, err := stepFindPinned(ctx, plan, inventory)
	if err != nil || hidden.Local != nil || hidden.Hashing {
		t.Fatalf("inventory@1 without content.read should hide the copy: %+v, %v", hidden, err)
	}
}
