package setup

import (
	"maps"
	"testing"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

type fakeStoreRootsEditor struct {
	roots    map[string]string
	revision string
	writes   int
}

func (f *fakeStoreRootsEditor) ReadUser() (wire.UserReadResultV2, error) {
	snapshot := &wire.UserSnapshotV2{Revision: f.revision}
	if f.roots != nil {
		snapshot.Entries = []wire.Entry{{Key: localsource.StoreRootsKey, Value: &wire.Value{Kind: wire.ValueKindTextMap, TextMap: maps.Clone(f.roots)}}}
	}
	return wire.UserReadResultV2{Outcome: wire.ReadOutcomeRead, Snapshot: snapshot}, nil
}

func (f *fakeStoreRootsEditor) ReplaceUser(expected string, changes []wire.Change) (wire.UserReplaceResultV2, error) {
	if expected != f.revision {
		return wire.UserReplaceResultV2{Outcome: wire.ReplaceOutcomeConflict}, nil
	}
	if len(changes) != 1 || changes[0].Key != localsource.StoreRootsKey || changes[0].Set == nil {
		return wire.UserReplaceResultV2{Outcome: wire.ReplaceOutcomeInvalid}, nil
	}
	f.roots, f.revision = maps.Clone(changes[0].Set.TextMap), f.revision+"+"
	f.writes++
	return wire.UserReplaceResultV2{Outcome: wire.ReplaceOutcomeApplied}, nil
}

// TestWriteStoreRootKeepsOtherStores sets the picture store's folder in
// storage.local_store_roots beside a chat store, and writes nothing when the
// folder is already set.
func TestWriteStoreRootKeepsOtherStores(t *testing.T) {
	editor := &fakeStoreRootsEditor{roots: map[string]string{"oa-chat-1": `D:\models`}, revision: "r1"}
	if err := WriteStoreRoot(editor, localsource.SetupPictureStore, `C:\Users\p\AppData\Local\OA\m\pt`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"oa-chat-1": `D:\models`, localsource.SetupPictureStore: `C:\Users\p\AppData\Local\OA\m\pt`}
	if !maps.Equal(editor.roots, want) || editor.writes != 1 {
		t.Fatalf("roots %v after %d writes", editor.roots, editor.writes)
	}
	if err := WriteStoreRoot(editor, localsource.SetupPictureStore, `C:\Users\p\AppData\Local\OA\m\pt`); err != nil || editor.writes != 1 {
		t.Fatalf("unchanged folder written again: %v %d", err, editor.writes)
	}
}
