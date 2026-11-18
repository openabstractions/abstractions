package setup

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// theNoiseEngineFolder is the folder name TheNoise's provider gives its
// engine's manifest and file record in its state folder.
const theNoiseEngineFolder = "thenoise-0.9.1"

// sourcePackageManifest is provider's package manifest as this package's own
// fixture: testdata/engine-packages/<provider>/oa-engine.json, a copy of the
// provider's package manifest (scripts/core_fixture_copies_test.py keeps it equal).
func sourcePackageManifest(provider string) (string, error) {
	_, here, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(here), "testdata", "engine-packages", provider, "oa-engine.json"), nil
}

// TestTheNoiseFolderLimitAndExtensionsComeFromItsPackageManifest runs the
// short-batch-folder rule and the expected declaration against a package
// manifest, and refuses a folder longer than its limit with the limit named.
func TestTheNoiseFolderLimitAndExtensionsComeFromItsPackageManifest(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "oa-engine.json")
	source, _ := sourcePackageManifest(theNoiseProviderID)
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	limit := len(filepath.Clean(dir)) + 7
	raw = []byte(strings.Replace(string(raw), `"install_folder_max_utf16": 87`, `"install_folder_max_utf16": `+strconv.Itoa(limit), 1))
	if err := os.WriteFile(manifest, raw, 0600); err != nil {
		t.Fatal(err)
	}
	prior := enginePackageManifestPath
	enginePackageManifestPath = func(string) (string, error) { return manifest, nil }
	t.Cleanup(func() { enginePackageManifestPath = prior })
	if err := shortBatchFolder(filepath.Join(dir, "short")); err != nil {
		t.Fatalf("a folder within the limit: %v", err)
	}
	err = shortBatchFolder(filepath.Join(dir, "longer-than-the-limit"))
	if err == nil || !strings.Contains(err.Error(), strconv.Itoa(limit)) {
		t.Fatalf("a longer folder: %v", err)
	}
	m, err := enginePackageManifest(theNoiseProviderID)
	if err != nil {
		t.Fatal(err)
	}
	extensions := manifestExtensions(m)
	if len(extensions) != 4 || extensions[1].Profile != "image" || extensions[1].Key != "thenoise/steps" {
		t.Fatalf("declared extensions %+v", extensions)
	}
}
