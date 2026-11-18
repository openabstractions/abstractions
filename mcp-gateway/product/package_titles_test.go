package product

import (
	"os"
	"path/filepath"
	"testing"
)

// The llama.cpp package as its installer places it gives the model list its
// title; a provider no package declares keeps the earlier release's row.
func TestEngineTitleReadsTheInstalledPackageManifest(t *testing.T) {
	tools := t.TempDir()
	root := filepath.Join(tools, "engines", "llamacpp")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join("..", "..", "adopters", "llamacpp", "manifest")
	for _, name := range []string{"oa-engine.json", "declaration.json"} {
		raw, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	saved := packageTitleFolders
	packageTitleFolders = func() []string { return []string{tools} }
	t.Cleanup(func() { packageTitleFolders = saved })

	if got, ok := EngineTitle(ModelHost); !ok || got != "OpenAbstractions for llama.cpp" {
		t.Errorf("EngineTitle(%q) = %q, %v; want the package manifest's title", ModelHost, got, ok)
	}
	if got, ok := EngineTitle(Diffusers); !ok || got != "Diffusers Image" {
		t.Errorf("EngineTitle(%q) = %q, %v; want the declared package title", Diffusers, got, ok)
	}
}
