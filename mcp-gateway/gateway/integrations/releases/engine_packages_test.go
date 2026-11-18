package releases

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tableWithEngines is installedTable with the engine packages a release
// publishes under their own key.
var tableWithEngines = strings.Replace(installedTable, `"release_tag": "v0.9.1",`, `"release_tag": "v0.9.1",
  "engine_packages": [
    {"name": "llama.cpp-vulkan", "version": "b13171-oa.3", "file": "OpenAbstractions-for-llama.cpp-0.9.1.zip",
     "url": "https://github.com/openabstractions/redist/releases/download/v0.9.1/OpenAbstractions-for-llama.cpp-0.9.1.zip",
     "sha256": "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB", "bytes": 2000},
    {"name": "elsewhere", "version": "1", "file": "..\\x.zip", "url": "https://example.invalid/x.zip",
     "sha256": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc", "bytes": 1}
  ],`, 1)

// A table with engine packages reads them under their own key; the
// integrations reader, which is the 0.9.1 preview's unchanged, reads the
// same rows as from a table without them. A malformed row, another
// release's table and no table give no engine package.
func TestEnginePackageRowsAreReadBesideTheIntegrations(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, InstalledTableName)
	if err := os.WriteFile(path, []byte(tableWithEngines), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, ok := readInstalledTable(path, "0.9.1")
	if !ok || len(rows) != 2 || rows[1].File != "OpenAbstractions-for-Claude-0.9.1.msi" {
		t.Fatalf("the integrations reader read %v %+v beside the engine packages", ok, rows)
	}
	engines := readEnginePackages(path, "0.9.1")
	if len(engines) != 1 || engines[0].Name != "llama.cpp-vulkan" || engines[0].Bytes != 2000 || engines[0].SHA256 != strings.Repeat("b", 64) {
		t.Fatalf("engine packages %+v", engines)
	}
	if got := readEnginePackages(path, "0.9.2"); got != nil {
		t.Fatalf("another release's table gave %+v", got)
	}
	if err := os.WriteFile(path, []byte(installedTable), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readEnginePackages(path, "0.9.1"); len(got) != 0 {
		t.Fatalf("a table without engine packages gave %+v", got)
	}
	if got := readEnginePackages(filepath.Join(dir, "absent.json"), "0.9.1"); got != nil {
		t.Fatalf("no table gave %+v", got)
	}
}
