package main

import (
	"context"
	"errors"
	"net/http"
	"testing"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// readOnlySettings is a settings store that reads and refuses every write.
type readOnlySettings struct{ writes int }

func (*readOnlySettings) ReadUser() (wire.UserReadResultV2, error) {
	return wire.UserReadResultV2{Outcome: wire.ReadOutcomeRead, Snapshot: &wire.UserSnapshotV2{Revision: "1"}}, nil
}

func (s *readOnlySettings) ReplaceUser(string, []wire.Change) (wire.UserReplaceResultV2, error) {
	s.writes++
	return wire.UserReplaceResultV2{Outcome: wire.ReplaceOutcomeNotPermitted}, nil
}

// TestChatStoreRefusalShownFromStoreError saves a chosen chat folder into
// settings that refuse the write; the person reads one plain sentence.
func TestChatStoreRefusalShownFromStoreError(t *testing.T) {
	settings := &readOnlySettings{}
	prior := setup.SetupStoreRootsEditor
	setup.SetupStoreRootsEditor = func(context.Context) (setup.StoreRootsEditor, error) { return settings, nil }
	t.Cleanup(func() { setup.SetupStoreRootsEditor = prior })
	err := saveModelHostFolder(t.Context(), "oa-chat-0123456789abcdef01234567", t.TempDir())
	var status *modelHostStatusError
	if !errors.As(err, &status) || status.status != http.StatusServiceUnavailable || settings.writes != 1 ||
		status.err.Error() != "OpenAbstractions couldn't save this folder as a place for models. Try again." {
		t.Fatalf("answered %v after %d writes", err, settings.writes)
	}
}
