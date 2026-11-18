package setup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// sourcePackageManifest is provider's package manifest as this package's own
// fixture: testdata/engine-packages/<provider>/oa-engine.json, a copy of the
// provider's package manifest (scripts/core_fixture_copies_test.py keeps it equal).
func sourcePackageManifest(provider string) (string, error) {
	// A build with -trimpath records a module path here; go test runs in the
	// package folder, which then stands in for it.
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Dir(here)
	if !filepath.IsAbs(dir) {
		var err error
		if dir, err = os.Getwd(); err != nil {
			return "", err
		}
	}
	return filepath.Join(dir, "testdata", "engine-packages", provider, "oa-engine.json"), nil
}

// The formats of the installed packages come from the manifests in the
// packages and engines folders beside the Panel.
func TestInstalledPackageFormatsReadEveryInstalledManifest(t *testing.T) {
	tools := t.TempDir()
	write := func(folder, formats string) {
		dir := filepath.Join(tools, folder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		source, _ := sourcePackageManifest("pytorch-image")
		raw, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		m["parts"] = []map[string]any{{"role": "weights", "formats": strings.Split(formats, ","), "required": true, "loans": []string{"path"}}}
		out, _ := json.Marshal(m)
		if err := os.WriteFile(filepath.Join(dir, "oa-engine.json"), out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("packages/a", "gguf")
	write("engines/template", "safetensors,gguf")
	prior := enginePackageManifestPath
	enginePackageManifestPath = func(provider string) (string, error) {
		return filepath.Join(tools, "packages", provider, "oa-engine.json"), nil
	}
	t.Cleanup(func() { enginePackageManifestPath = prior })
	if got := InstalledPackageFormats(); strings.Join(got, ",") != "gguf,safetensors" {
		t.Fatalf("formats %v", got)
	}
}
