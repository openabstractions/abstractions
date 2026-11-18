//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The pass after an update keeps the moved-aside copy the retained update's
// Undo names, removes the others, and removes nothing while a record cannot
// be read.
func TestPruneKeepsTheCopyAnUndoNeeds(t *testing.T) {
	const digest = "f3b98f085395ce70d86c1d0c0f4aecf7a2533b8858566df41ecc8188fdfc2eb5"
	fixture := func(t *testing.T) (root, stage, undo, stale string) {
		root = filepath.Join(t.TempDir(), "agent-integrations")
		if err := os.Mkdir(root, 0o700); err != nil {
			t.Fatal(err)
		}
		stage = filepath.Join(root, "oa-claude-integration.exe."+digest+".tmp")
		undo = stage + ".previous"
		stale = filepath.Join(root, "oa-opencode-integration.exe."+digest+".tmp.previous")
		for _, name := range []string{filepath.Join(root, "oa-claude-integration.exe"), undo, stale} {
			if err := os.WriteFile(name, []byte("fixture; never executed"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return root, stage, undo, stale
	}
	prune := func(root string) func(context.Context, func(string) bool) (int, int) {
		return func(ctx context.Context, keep func(string) bool) (int, int) {
			return setup.PruneMovedAgentImages(ctx, root, keep)
		}
	}
	exists := func(path string) bool { _, err := os.Stat(path); return err == nil }
	t.Run("retained_undo", func(t *testing.T) {
		root, stage, undo, stale := fixture(t)
		pruneMovedAgentImagesWith(t.Context(), func(party setup.AgentParty) (applications.AgentUpdateResult, error) {
			if party != setup.AgentParty("claude") {
				return applications.AgentUpdateResult{Outcome: applications.OutcomeUnknown}, nil
			}
			return applications.AgentUpdateResult{Outcome: applications.OutcomeApplied, Intent: "intent", StagedImages: []applications.AgentUpdateImage{{Application: "oa-claude-integration", Program: stage}}}, nil
		}, prune(root))
		if !exists(undo) || exists(stale) {
			t.Fatalf("undo copy kept=%t, stale copy kept=%t", exists(undo), exists(stale))
		}
	})
	t.Run("records_unreadable", func(t *testing.T) {
		root, _, undo, stale := fixture(t)
		pruneMovedAgentImagesWith(t.Context(), func(setup.AgentParty) (applications.AgentUpdateResult, error) {
			return applications.AgentUpdateResult{}, errors.New("runtime unavailable")
		}, prune(root))
		if !exists(undo) || !exists(stale) {
			t.Fatalf("undo copy kept=%t, stale copy kept=%t", exists(undo), exists(stale))
		}
	})
}
