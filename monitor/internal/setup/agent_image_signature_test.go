//go:build windows || darwin || linux

package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A helper copy carries the installed gateway's detached signature and the
// helper's documents placed beside the gateway under the helper's name, with
// their signatures; without them the copy has none.
func TestAgentHelperCopyCarriesItsSignature(t *testing.T) {
	dir := t.TempDir()
	source, copied := filepath.Join(dir, "gateway"), filepath.Join(t.TempDir(), "oa-acme-integration")
	leaves := []string{".p7s", ".OA_APPLICATION_MANIFEST.json", ".OA_APPLICATION_MANIFEST.json.p7s", ".OA_PANEL_MANIFEST.json", ".OA_PANEL_MANIFEST.json.p7s"}
	for _, leaf := range leaves {
		from := filepath.Join(dir, "oa-acme-integration") + leaf
		if leaf == ".p7s" {
			from = source + leaf
		}
		if err := os.WriteFile(from, []byte("content"+leaf), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copyAgentSignature(source, copied)
	for _, leaf := range leaves {
		if raw, err := os.ReadFile(copied + leaf); err != nil || !bytes.Equal(raw, []byte("content"+leaf)) {
			t.Fatalf("copy's %s %q %v", leaf, raw, err)
		}
	}
	copyAgentSignature(filepath.Join(t.TempDir(), "gateway"), copied)
	for _, leaf := range leaves {
		if _, err := os.Stat(copied + leaf); !os.IsNotExist(err) {
			t.Fatalf("a copy of a helper without %s keeps one: %v", leaf, err)
		}
	}
}
