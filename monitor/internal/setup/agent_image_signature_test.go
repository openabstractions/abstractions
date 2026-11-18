//go:build windows || darwin || linux

package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A helper copy carries the installed helper's detached signature; a helper
// without one leaves its copy without one.
func TestAgentHelperCopyCarriesItsSignature(t *testing.T) {
	dir := t.TempDir()
	source, copied := filepath.Join(dir, "helper"), filepath.Join(dir, "copy")
	if err := os.WriteFile(source+".p7s", []byte("signature"), 0o600); err != nil {
		t.Fatal(err)
	}
	copyAgentSignature(source, copied)
	if raw, err := os.ReadFile(copied + ".p7s"); err != nil || !bytes.Equal(raw, []byte("signature")) {
		t.Fatalf("copy's signature %q %v", raw, err)
	}
	copyAgentSignature(filepath.Join(dir, "unsigned"), filepath.Join(dir, "unsigned-copy"))
	if _, err := os.Stat(filepath.Join(dir, "unsigned-copy.p7s")); !os.IsNotExist(err) {
		t.Fatalf("an unsigned helper's copy has a signature: %v", err)
	}
}
