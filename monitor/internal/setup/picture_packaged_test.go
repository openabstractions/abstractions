package setup

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// Provider kit INF-MP16, "Listing": a picture set counts as installed while
// each of its files lies in OA's picture folder at its pinned size, or OA's
// model store holds the file as an admitted package after the runtime
// removed its plain copy. A file in neither place leaves the set out.
func TestPictureSetsCountPackagedFiles(t *testing.T) {
	root := t.TempDir()
	main, vae := strings.Repeat("a", 64), strings.Repeat("b", 64)
	files := []localsource.PinnedFile{{Path: "set/main.safetensors", Size: 4, SHA256: main},
		{Path: "set/vae.safetensors", Size: 3, SHA256: vae}}
	pinned := localsource.NewPinned(files, []localsource.PinnedModel{{Name: "set", Files: []string{"set/main.safetensors", "set/vae.safetensors"}}})
	if err := os.MkdirAll(filepath.Join(root, "set"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "set", "vae.safetensors"), []byte("vae"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := picturesComplete(pinned, root, nil); len(got) != 0 {
		t.Fatalf("a set with a missing file is installed: %v", got)
	}
	if got := picturesComplete(pinned, root, map[string]bool{"sha256:" + vae: true}); len(got) != 0 {
		t.Fatalf("a package of another file completed the set: %v", got)
	}
	if got := picturesComplete(pinned, root, map[string]bool{"sha256:" + main: true}); !slices.Equal(got, []string{"set"}) {
		t.Fatalf("installed %v, want the set whose missing file is packaged", got)
	}
}
