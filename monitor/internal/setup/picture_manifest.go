package setup

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/openabstractions/abstraction-facade/go/client"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// pictureChangeObserver waits for the picture store's next change.
type pictureChangeObserver interface {
	Observe(ctx context.Context, cursor string, maxChanges, waitMS int64) (content.ChangePage, error)
}

// errPictureManifestMissing is a set the picture store does not list as one
// complete manifest before the caller's context ends.
var errPictureManifestMissing = errors.New("the picture store does not list the set as a complete model")

// pictureStoreManifestID is the id of the manifest the picture store lists
// for the complete set name. It reads the store's listing again after each
// change the store reports, until the set is listed or ctx ends.
func pictureStoreManifestID(ctx context.Context, inventory pictureInventoryReader, changes pictureChangeObserver, name string) (string, error) {
	cursor := ""
	if changes != nil {
		page, err := changes.Observe(ctx, "", 1, 0)
		if err == nil && page.Outcome == content.ChangePageOutcomePage {
			cursor = page.Next
		}
	}
	for {
		id, err := listedPictureManifest(ctx, inventory, name)
		if err != nil || id != "" {
			return id, err
		}
		if changes == nil || cursor == "" {
			return "", errPictureManifestMissing
		}
		page, err := changes.Observe(ctx, cursor, 256, observeWait(ctx))
		if ctx.Err() != nil {
			return "", errPictureManifestMissing
		}
		if err != nil || page.Outcome != content.ChangePageOutcomePage {
			return "", errPictureManifestMissing
		}
		cursor = page.Next
	}
}

// observeWait is the longest one change wait the store allows, within the
// caller's deadline.
func observeWait(ctx context.Context) int64 {
	const most = 30000
	deadline, ok := ctx.Deadline()
	if !ok {
		return most
	}
	return min(most, max(0, time.Until(deadline).Milliseconds()))
}

// listedPictureManifest reads every page of the picture store's listing and
// answers the id of the manifest named {oa-picture, name}, empty when none.
func listedPictureManifest(ctx context.Context, inventory pictureInventoryReader, name string) (string, error) {
	want := content.Name{Scheme: storeconfig.SetupPictureStore, Name: name}
	var continuation string
	seen := map[string]bool{}
	for {
		page, err := inventory.ListStore(ctx, storeconfig.SetupPictureStore, continuation, 128)
		if err != nil {
			return "", err
		}
		if page.Outcome != content.InventoryOutcomePage {
			return "", errPictureStoreInventory
		}
		for _, held := range page.Manifests {
			if slices.Contains(held.Manifest.Names, want) {
				return held.Manifest.ID, nil
			}
		}
		if page.Complete || page.Continuation == "" || seen[page.Continuation] {
			return "", nil
		}
		continuation = page.Continuation
		seen[continuation] = true
	}
}

// runtimePictureStore binds the runtime's storage inventory and change
// observation for the picture store.
func runtimePictureStore(ctx context.Context) (pictureInventoryReader, pictureChangeObserver, error) {
	machine := discoverRuntime()
	inventory, err := machine.ResolveStorageInventory(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, nil, err
	}
	changes, err := machine.ResolveStorageChanges(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return inventory, nil, nil
	}
	return inventory, changes, nil
}
