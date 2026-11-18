package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The owner's preview: OpenCode and ComfyUI installed for the account from
// one preview, then Setup of the next build of the same version with its
// packages in the subfolder packages. The package list that build installs
// names each of its packages and the release the preview precedes, so the
// account's pass reads its core as that release, finds a target for both
// copies and takes each file from beside Setup.
func TestTheNextPreviewsSetupReplacesTheAccountsPackagesFromBesideIt(t *testing.T) {
	type installedCopy struct{ product, title string }
	installed := map[string]installedCopy{
		"{8E0B8005-0E00-5720-9556-E5B984F15A96}": {"{0049D9C8-B202-4943-B757-643AA644919E}", "OpenAbstractions for OpenCode"},
		"{E850FD30-7D24-59C1-8625-AD2F515808B9}": {"{0FC77292-03CA-48B7-8552-3A450557BBCE}", "OpenAbstractions for ComfyUI"},
	}
	install, setupFolder := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(install, "catalog"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(setupFolder, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The rows installer/apps/catalog_list.py writes for the packages of the
	// build (integration_packages.table_rows), beside the rows of 0.9.0.
	var embedded struct {
		ReleaseTag   string           `json:"release_tag"`
		Integrations []map[string]any `json:"integrations"`
	}
	if err := json.Unmarshal(adopterAssetsJSON, &embedded); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	build := 0
	for code, copy := range installed {
		build++
		name := strings.ReplaceAll(copy.title, " ", "-") + "-0.9.1.msi"
		body := []byte("the package of the next build of " + copy.title)
		if err := os.WriteFile(filepath.Join(setupFolder, "packages", name), body, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(body)
		app := strings.ToLower(strings.TrimPrefix(copy.title, "OpenAbstractions for "))
		embedded.Integrations = append(embedded.Integrations, map[string]any{
			"upgrade_code": code, "app": app, "version": "0.9.1", "min_core": "0.9.1", "title": app,
			"file": name, "sha256": hex.EncodeToString(sum[:]), "bytes": len(body),
			"product_code": "{AAAAAAAA-0000-4000-8000-00000000004" + string(rune('0'+build)) + "}",
			"machine":      true, "keeps_host_files": true, "publisher": "OpenAbstractions",
			"installer_url": "https://github.com/openabstractions/redist/releases/download/v0.9.1/" + name,
		})
		files[code] = filepath.Join(setupFolder, "packages", name)
	}
	// The build writes its own core's release, the one the preview precedes,
	// while the pins it was built from name the last published release.
	if embedded.ReleaseTag != "v0.9.0" {
		t.Fatalf("the pins name %s; this test holds a preview of 0.9.1 built from the pins of 0.9.0", embedded.ReleaseTag)
	}
	embedded.ReleaseTag = "v0.9.1"
	table, err := json.Marshal(embedded)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(install, "catalog", "releases.json"), table, 0o600); err != nil {
		t.Fatal(err)
	}

	restoreRows := InstalledIntegrationRowsAt(filepath.Join(install, "tools", "Abstraction Panel.exe"))
	savedSource, savedInstalled, savedProduct, savedPlaced := SetupSourceFolder, installedIntegration, installedProduct, placedIntegration
	t.Cleanup(func() {
		restoreRows()
		SetupSourceFolder, installedIntegration, installedProduct, placedIntegration = savedSource, savedInstalled, savedProduct, savedPlaced
	})
	SetupSourceFolder = setupFolder
	installedIntegration = func(code string) (string, string, bool, error) {
		copy, ok := installed[code]
		return "0.9.1", copy.title, ok, nil
	}
	installedProduct = func(code string) (string, error) { return installed[code].product, nil }
	placedIntegration = func(context.Context, string) (string, bool, error) { return "", false, nil }

	core, err := ReleaseVersion()
	if err != nil || core != "0.9.1" {
		t.Fatalf("the preview's core reads its version as %q (%v), want the release it precedes, 0.9.1", core, err)
	}
	results := catalogForTarget("windows", "amd64").PendingIntegrationUpdates(t.Context(), core)
	found := map[string]bool{}
	for _, result := range results {
		if result.Err != nil || !result.Ready() {
			t.Fatalf("an account copy has no target: %+v", result)
		}
		code := result.Target.UpgradeCode
		if got := setupSourcePackage(result.Target.File, result.Target.Bytes); got != files[code] {
			t.Fatalf("%s comes from %q, want %q", result.Title, got, files[code])
		}
		found[code] = true
	}
	if len(found) != len(installed) {
		t.Fatalf("the pass found targets for %v of %d account copies: %+v", found, len(installed), results)
	}
}
