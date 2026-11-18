package setup

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// changingPictureStore lists its set only after it reported one change.
type changingPictureStore struct {
	listedPictureStore
	changed atomic.Bool
	waits   atomic.Int32
}

func (s *changingPictureStore) ListStore(ctx context.Context, store, cursor string, limit int64) (content.InventoryPage, error) {
	page, err := s.listedPictureStore.ListStore(ctx, store, cursor, limit)
	if !s.changed.Load() {
		page.Manifests = nil
	}
	return page, err
}

func (s *changingPictureStore) Observe(_ context.Context, cursor string, _, waitMS int64) (content.ChangePage, error) {
	if cursor == "" {
		return content.ChangePage{Outcome: content.ChangePageOutcomePage, Next: "c0"}, nil
	}
	s.waits.Add(1)
	s.changed.Store(true)
	return content.ChangePage{Outcome: content.ChangePageOutcomePage, Next: "c1",
		Changes: []content.Change{{Sequence: 1, Kind: content.ChangeKindAdded, Digest: "sha256:" + strings.Repeat("7", 64), Size: 1}}}, nil
}

// TestSetupReadsManifestIDFromListStore reads a placed set's manifest id
// from the picture store's listing, waiting for the store's change when the
// set is not listed yet.
func TestSetupReadsManifestIDFromListStore(t *testing.T) {
	id := "sha256:" + strings.Repeat("7", 64)
	store := &changingPictureStore{listedPictureStore: listedPictureStore{name: "set", id: id}}
	got, err := pictureStoreManifestID(t.Context(), store, store, "set")
	if err != nil || got != id || store.waits.Load() != 1 {
		t.Fatalf("id %q, %v after %d waits", got, err, store.waits.Load())
	}
	if _, err := pictureStoreManifestID(t.Context(), listedPictureStore{name: "other", id: id}, nil, "set"); !errors.Is(err, errPictureManifestMissing) {
		t.Fatalf("an unlisted set: %v", err)
	}
}
