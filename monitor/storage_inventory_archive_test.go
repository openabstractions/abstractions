package main

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-download/go/archive"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// B3: the inventory lists the download archive's models. The Storage page
// names the archive "in your download archive" where a model also is, and
// counts its copies toward no total on this PC.
func TestStorageInventoryNamesTheDownloadArchiveAndCountsItNowhere(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	object := func(store, locator string) content.ObjectHolders {
		return content.ObjectHolders{Store: store, Object: content.Object{Locator: locator, Size: 2_000_000_000, Digest: digest, Evidence: content.EvidenceHashed}}
	}
	f := &storageInventoryFixture{pages: []content.InventoryPage{{
		Outcome: content.InventoryOutcomePage, Complete: true,
		Stores:  []content.Store{{Name: "oa-models"}, {Name: archive.StoreName}},
		Objects: []content.ObjectHolders{object("oa-models", "oa-models/"+digest), object(archive.StoreName, "models/llama.gguf")},
	}}}
	offerDigests(t, digest)
	view, err := readStorageInventory(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if view.Unclassified != 2_000_000_000 {
		t.Fatalf("this PC counts %d bytes, want the one local copy", view.Unclassified)
	}
	if len(view.Large) != 1 || view.Large[0].Store != "oa-models" {
		t.Fatalf("large items = %+v", view.Large)
	}
	if len(view.Matches) != 1 || !reflect.DeepEqual(view.Matches[0].Places, []string{"in your download archive", "oa-models"}) {
		t.Fatalf("matches = %+v", view.Matches)
	}
}
