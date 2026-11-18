package releases

import (
	"os"
	"path/filepath"
	"testing"
)

// olderList is a catalog\apps.json as an earlier core's Setup wrote it: the
// list of things to add, with no integrations table beside it.
const olderList = `{
 "serial": 9001,
 "entries": [
  {"application": "claude", "title": "Claude", "kind": "integration", "download": "https://openabstractions.org/apps/claude",
   "installer_url": "", "size": 0, "sha256": "", "signer": "openabstractions-release", "minimum_core": "0.9.1",
   "app_download": "https://claude.com/download", "needs": ""}
 ]
}
`

const installedTable = `{
  "release_tag": "v0.9.1",
  "integrations": [
    {"upgrade_code": "{BAAABF68-5FF6-5ED0-8742-7BDF0223D0FB}", "app": "claude", "version": "0.9.0", "min_core": "0.9.0",
     "core_below": "0.9.1", "title": "Claude", "earlier_copy": true},
    {"upgrade_code": "{BAAABF68-5FF6-5ED0-8742-7BDF0223D0FB}", "app": "claude", "version": "0.9.1", "min_core": "0.9.1",
     "title": "Claude", "file": "OpenAbstractions-for-Claude-0.9.1.msi",
     "sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bytes": 1000,
     "product_code": "{11111111-2222-3333-4444-555555555555}", "machine": true},
    {"upgrade_code": "not a code", "app": "codex", "version": "0.9.1", "min_core": "0.9.1"},
    {"upgrade_code": "{746FC953-DDD3-5F2A-983D-DCC39A4A4CF2}", "app": "codex", "version": "0.9.1", "min_core": "0.9.1",
     "file": "..\\..\\elsewhere.msi"}
  ]
}
`

// A program in an installation's tools folder reads the table Setup wrote
// into the installation's catalog folder when it is for this release; an
// installation an earlier core left with only its apps.json, or a table of
// an earlier release, reads as none.
func TestInstalledTableIsReadFromTheProgramsOwnInstallation(t *testing.T) {
	root := filepath.Join(t.TempDir(), "OpenAbstractions")
	exe := filepath.Join(root, "tools", "openabstractions.exe")
	catalog := CatalogFolder(exe)
	if catalog != filepath.Join(root, "catalog") {
		t.Fatalf("catalog folder %s", catalog)
	}
	if err := os.MkdirAll(catalog, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(catalog, "apps.json"), []byte(olderList), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(catalog, InstalledTableName)
	if rows, ok := readInstalledTable(path, "0.9.1"); ok || rows != nil {
		t.Fatalf("an installation with only an older apps.json read %v", rows)
	}
	if err := os.WriteFile(path, []byte(installedTable), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readInstalledTable(path, "0.9.2"); ok {
		t.Fatal("a table of release 0.9.1 was read by a 0.9.2 build")
	}
	rows, ok := readInstalledTable(path, "0.9.1")
	if !ok || len(rows) != 2 {
		t.Fatalf("read %v %v; want the two well-formed rows", ok, rows)
	}
	// A preview of 0.9.1 is built from the pins of 0.9.0: its table names
	// the release it precedes, and that release is its core's version.
	preview, ok := readInstalledRelease(path, "0.9.0")
	if !ok || preview.core != "0.9.1" || len(preview.rows) != 2 {
		t.Fatalf("a 0.9.1 preview built from 0.9.0's pins read %+v %v; want release 0.9.1 and its two rows", preview, ok)
	}
	if core, _, ok := InstalledReleaseAt(exe); ok && core != "0.9.1" {
		t.Fatalf("the installation's release reads %q", core)
	}
	got := rows[1]
	if got.Version != "0.9.1" || !got.Machine || got.Bytes != 1000 || got.ProductCode == "" || !got.Release().Installable {
		t.Fatalf("row %+v", got)
	}
	if err := os.WriteFile(path, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := readInstalledTable(path, "0.9.1"); ok {
		t.Fatal("a damaged table was read")
	}
}

// The macOS Panel inside its app bundle and the runtime beside the bundle
// read one catalog folder.
func TestCatalogFolderOfAMacPanelIsTheRuntimes(t *testing.T) {
	bin := filepath.Join(t.TempDir(), ".local", "bin")
	panel := filepath.Join(bin, "Abstraction Panel.app", "Contents", "MacOS", "panel")
	runtime := filepath.Join(bin, "openabstractions")
	if got, want := CatalogFolder(panel), CatalogFolder(runtime); got != want || want != filepath.Join(filepath.Dir(bin), "catalog") {
		t.Fatalf("the Panel reads %s, the runtime %s", got, want)
	}
}
