//go:build windows

package setup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

var pictureOperatorSeq atomic.Int64

// pictureSetsSource is OA's picture store holding the two picture sets a
// 0.9.1 preview placed, each model file hashed.
type pictureSetsSource struct{ manifests []content.ManifestHolders }

func (s pictureSetsSource) page() content.SourcePage {
	return content.SourcePage{Outcome: content.SourcePageOutcomePage,
		Stores: []content.Store{{Name: storeconfig.SetupPictureStore, Program: "inventoryd", Locator: "opaque:picture", Rule: "fixture",
			Present: true, Errors: []content.StoreError{}, Placement: content.PlacementLocal}},
		Manifests: s.manifests, Objects: []content.ObjectHolders{}, Dangling: []content.Dangling{}, Changes: []content.SourceChange{}, Complete: true}
}
func (s pictureSetsSource) Snapshot(string, int64) (content.SourcePage, error) { return s.page(), nil }
func (s pictureSetsSource) Verify(string) (content.SourcePage, error)          { return s.page(), nil }

// The picture sets a preview placed stay listed to Setup after the
// installed digest reads leave: operator@1 pages every file of both sets,
// and Setup's snapshot read of OA's picture store completes through it.
func TestPictureSetStaysCompleteAfterDigestRulesLeave(t *testing.T) {
	var source pictureSetsSource
	for i, plan := range []ModelPlan{ApprovedBF16Plan(), PictureModelChoices()[0]} {
		for j, asset := range plan.Assets {
			if assetRoles[asset.ID] == "" {
				continue
			}
			m := content.Manifest{ID: fmt.Sprintf("set-%d-%d", i, j), Addressing: content.AddressingName, Kind: "abstraction.model/descriptor@1",
				Store: storeconfig.SetupPictureStore, Names: []content.Name{{Scheme: storeconfig.SetupPictureStore, Name: asset.Path}},
				Entries: []content.Entry{{Role: "weights", Digest: "sha256:" + asset.Download.SHA256, Size: asset.Download.Bytes,
					MediaType: "application/octet-stream", Evidence: content.EvidenceHashed, Locator: asset.Path}}}
			source.manifests = append(source.manifests, content.ManifestHolders{Manifest: m, Holds: []content.Hold{}})
		}
	}
	if len(source.manifests) < 2 {
		t.Fatalf("the two picture sets name %d model files", len(source.manifests))
	}
	endpoint := fmt.Sprintf(`\\.\pipe\oa-test-picture-operator-%d-%d`, os.Getpid(), pictureOperatorSeq.Add(1))
	noBytes := func(context.Context, *identity.Peer, string) error { return errors.New("no content.read") }
	host, err := storageservice.Listen(endpoint, storage.NewForeignStore("fixture", t.TempDir(), ""), noBytes)
	if err != nil {
		t.Fatal(err)
	}
	permit := func(context.Context, *identity.Peer, string) error { return nil }
	sources := func(context.Context) []storageservice.DesignatedSource {
		return []storageservice.DesignatedSource{{Program: "inventoryd", Stores: []string{storeconfig.SetupPictureStore}, Reader: source}}
	}
	if err := host.EnableInventory(permit, sources); err != nil {
		t.Fatal(err)
	}
	if err := host.EnableOperator(permit); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		//unchecked: the test is ending; Serve's own result is read below
		host.Close()
		<-done
	})
	transport := listen.FrameClient{Endpoint: endpoint}
	operator := content.NewStorageOperatorClient(transport).WithContext(ctx)

	page, err := operator.ListStore(storeconfig.SetupPictureStore, "", 128)
	if err != nil || page.Outcome != content.InventoryOutcomePage || len(page.Manifests) != len(source.manifests) {
		t.Fatalf("operator@1 lists %+v, %v; want %d model files", page, err, len(source.manifests))
	}
	if complete, err := readPictureInventorySnapshot(ctx, operator); err != nil || !complete {
		t.Fatalf("Setup's picture store read through operator@1: %v, %v", complete, err)
	}
	hidden, err := content.NewInventoryClient(transport).WithContext(ctx).ListStore(storeconfig.SetupPictureStore, "", 128)
	if err != nil || len(hidden.Manifests) != 0 {
		t.Fatalf("inventory@1 without content.read lists %+v, %v", hidden, err)
	}
}
