package setup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// StoreRootsEditor is the typed config editor Setup writes the store folder
// setting through.
type StoreRootsEditor interface {
	ReadUser() (wire.UserReadResultV2, error)
	ReplaceUser(expected string, changes []wire.Change) (wire.UserReplaceResultV2, error)
}

// SetupStoreRootsEditor binds the runtime's config editor@2. Tests replace it.
var SetupStoreRootsEditor = func(ctx context.Context) (StoreRootsEditor, error) {
	binding, err := discoverRuntime().ResolveService(ctx, (&wire.ConfigEditorV2Dispatcher{}).ServiceContract(),
		client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return wire.NewConfigEditorV2Client(binding.Transport().WithContext(ctx)), nil
}

// WriteStoreRoot sets store's folder in storage.local_store_roots, keeping
// every other store's entry. A conflict with another save reads again once.
func WriteStoreRoot(editor StoreRootsEditor, store, folder string) error {
	for range 2 {
		user, err := editor.ReadUser()
		if err != nil {
			return err
		}
		if user.Outcome != wire.ReadOutcomeRead || user.Snapshot == nil {
			return fmt.Errorf("settings: your settings are %s", user.Outcome)
		}
		roots := map[string]string{}
		for _, entry := range user.Snapshot.Entries {
			if entry.Key == storeconfig.StoreRootsKey && entry.Value != nil && entry.Value.Kind == wire.ValueKindTextMap {
				roots = maps.Clone(entry.Value.TextMap)
			}
		}
		if roots[store] == folder {
			return nil
		}
		roots[store] = folder
		change := wire.Change{Key: storeconfig.StoreRootsKey, Set: &wire.Value{Kind: wire.ValueKindTextMap, TextMap: roots}}
		result, err := editor.ReplaceUser(user.Snapshot.Revision, []wire.Change{change})
		if err != nil {
			return err
		}
		switch result.Outcome {
		case wire.ReplaceOutcomeApplied:
			return nil
		case wire.ReplaceOutcomeConflict:
			continue
		}
		return fmt.Errorf("settings: the store folder was not saved: %s", result.Outcome)
	}
	return errors.New("settings: the store folders changed elsewhere")
}

// KeepStoreRoot writes store's folder to the setting. A failure writes a log
// line; inventoryd keeps reading the store's configuration file until Setup's
// next run writes the setting.
func KeepStoreRoot(ctx context.Context, store, folder string) {
	editor, err := SetupStoreRootsEditor(ctx)
	if err == nil {
		err = WriteStoreRoot(editor, store, folder)
	}
	if err != nil {
		slog.Warn("store folder for {store} not saved: {cause}", "component", "setup", "store", store, "cause", err)
	}
}
