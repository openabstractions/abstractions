package setup

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// A PyTorch root without the C++ runtime file its package manifest names is
// not ready on Windows x64, and is once the file is in place.
func TestAComponentWithoutItsRuntimeFileIsNotReady(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "engine-packages", "pytorch-image", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	const want = "engine/venv/Lib/site-packages/torch/lib/msvcp140.dll"
	if got := missingBuildRuntime(m, root, "windows", "amd64"); !slices.Equal(got, []string{want}) {
		t.Fatalf("missing = %v, want %s", got, want)
	}
	if got := missingBuildRuntime(m, root, "linux", "amd64"); len(got) != 0 {
		t.Fatalf("another platform's build counts: %v", got)
	}
	p := filepath.Join(root, filepath.FromSlash(want))
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, make([]byte, 643512), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := missingBuildRuntime(m, root, "windows", "amd64"); len(got) != 0 {
		t.Fatalf("missing after the file is placed: %v", got)
	}
}
