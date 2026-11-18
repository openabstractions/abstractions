package setup

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPruneMovedAgentImagesRemovesOnlyMovedCopies(t *testing.T) {
	root := filepath.Join(t.TempDir(), "agent-integrations")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{
		"oa-codex-integration.exe": false,
		"oa-codex-integration.exe.f3b98f085395ce70d86c1d0c0f4aecf7a2533b8858566df41ecc8188fdfc2eb5.tmp.previous": true,
		"notes.txt": false,
	}
	for name := range names {
		if err := os.WriteFile(filepath.Join(root, name), []byte("fixture; never executed"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	removed, kept := PruneMovedAgentImages(t.Context(), root)
	if removed != 1 || kept != 0 {
		t.Fatalf("removed=%d kept=%d", removed, kept)
	}
	for name, moved := range names {
		_, err := os.Stat(filepath.Join(root, name))
		if moved != os.IsNotExist(err) {
			t.Fatalf("%s: moved=%t stat=%v", name, moved, err)
		}
	}
}
