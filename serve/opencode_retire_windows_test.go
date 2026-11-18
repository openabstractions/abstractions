//go:build windows

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// The installed runtime starts with no --state-dir. Its OpenCode cleanup
// reads the fixed profile's manifest under the resolved runtime state, where
// earlier launchers recorded the access lists to restore; a private-state
// runtime leaves the account's profile alone.
func TestRetireEarlierOpenCodeUsesTheResolvedRuntimeState(t *testing.T) {
	var states []string
	saved := retireEarlierOpenCodeIn
	retireEarlierOpenCodeIn = func(state string) { states = append(states, state) }
	t.Cleanup(func() { retireEarlierOpenCodeIn = saved })

	retireEarlierOpenCode(runtimeFlags{stateDir: t.TempDir(), privateState: true})
	if len(states) != 0 {
		t.Fatalf("a private-state runtime retired the account's OpenCode profile under %v", states)
	}
	retireEarlierOpenCode(runtimeFlags{})
	root, err := boxRoot("")
	if err != nil {
		t.Fatal(err)
	}
	if len(states) != 1 || !filepath.IsAbs(states[0]) || states[0] != filepath.Dir(root) {
		t.Fatalf("cleanup state %v, want the resolved runtime state %s", states, filepath.Dir(root))
	}
}

// An earlier OpenCode record that names a profile other than the fixed
// oa.app.opencode is kept under a done name, byte for byte, and the profile
// it names is never removed.
func TestRetireFixedOpenCodeProfileLeavesAnotherRecordedProfile(t *testing.T) {
	state := t.TempDir()
	manifest := filepath.Join(openCodeAuthorityDir(state), "sandbox.json")
	if err := os.MkdirAll(filepath.Dir(manifest), 0o700); err != nil {
		t.Fatal(err)
	}
	record := []byte(`{"format":3,"profile":"oa.app.oa-retire-probe","phase":"ready","grants":[]}`)
	if err := os.WriteFile(manifest, record, 0o600); err != nil {
		t.Fatal(err)
	}
	retireFixedOpenCodeProfile(state)
	if _, err := os.Lstat(manifest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the record stays in place: %v", err)
	}
	kept, err := os.ReadFile(manifest + ".done")
	if err != nil || !bytes.Equal(kept, record) {
		t.Fatalf("the record was not kept as done: %q %v", kept, err)
	}
}
