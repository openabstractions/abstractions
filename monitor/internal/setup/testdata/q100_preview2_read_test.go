package setup

// Place this fixture in an isolated source tree at 405b956601036bb223f92450db83ef1067fa7898.
// It reads a current Q100 fixture with Preview 2's real Journal.Load, and
// inspects its old serialization in memory. It never advances Setup or saves
// into either source tree.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPreview2ReadsDroppedRetiredWithoutEffects(t *testing.T) {
	source, err := os.ReadFile("journal.go")
	pin := sha256.Sum256(bytes.ReplaceAll(source, []byte("\r\n"), []byte("\n")))
	if err != nil || hex.EncodeToString(pin[:]) != "dc212f8c7dc2e67e76d936a2c311d812cb222952adac76da1243ce8c1017ca5e" {
		t.Fatalf("Preview 2's exact journal reader is required: %v", err)
	}
	fixture := os.Getenv("OA_TEST100_CURRENT_PLAN_FIXTURE")
	if fixture == "" {
		t.Skip("the isolated current journal fixture is required")
	}
	if !filepath.IsAbs(fixture) {
		t.Fatal("the isolated fixture path must be absolute")
	}
	before, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var current struct {
		Dropped map[string][]Artifact `json:"dropped_retired"`
	}
	if err := json.Unmarshal(before, &current); err != nil || len(current.Dropped) == 0 {
		t.Fatalf("the supplied fixture has no dropped entries: %v", err)
	}
	state, err := (Journal{Path: fixture}).Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for id, pins := range current.Dropped {
		if len(pins) == 0 {
			t.Fatalf("fixture has no dropped package for %q", id)
		}
		if effect, found := state.Effects[id]; found || len(effect.Retired) != 0 {
			t.Fatalf("Preview 2 read a dropped component as an active effect: %q %+v", id, effect)
		}
	}
	old, err := json.Marshal(state)
	if err != nil || bytes.Contains(old, []byte(`"dropped_retired"`)) {
		t.Fatalf("the older reader unexpectedly carries dropped entries: %v", err)
	}
	after, err := os.ReadFile(fixture)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the prior reader changed the supplied fixture: %v", err)
	}
}
