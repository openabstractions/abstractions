//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// Registration holds a Linux program image only from a root-only folder: a
// system program is admitted with its FileKey, and the same bytes copied into
// a folder the account owns are refused as identity:untrusted_path.
func TestRegistryImageNeedsARootOnlyPath(t *testing.T) {
	system, err := filepath.EvalSymlinks("/usr/bin/true")
	if err != nil {
		t.Skip("no /usr/bin/true")
	}
	held, err := openRegistryProgramImage(t.Context(), fileid.Self, system)
	if err != nil {
		t.Fatalf("root-only image refused: %v", err)
	}
	if applicationV3HeldKey(held) == "" || applicationV3HeldProgram(held) != system || !registrationProgramCodeAccepted(held.Code, held.Proof) {
		t.Fatalf("held image %q key %q code %+v proof %v", applicationV3HeldProgram(held), applicationV3HeldKey(held), held.Code, held.Proof)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(system)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), "true")
	if err := os.WriteFile(copied, data, 0o755); err != nil {
		t.Fatal(err)
	}
	if held, err := openRegistryProgramImage(t.Context(), fileid.Self, copied); !errors.Is(err, errUntrustedImagePath) {
		held.Close()
		t.Fatalf("user-owned copy: %v, want %v", err, errUntrustedImagePath)
	}
}
