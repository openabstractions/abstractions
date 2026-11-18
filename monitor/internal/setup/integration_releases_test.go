package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// A core upgrade past a 0.9.0-era integration's core_below updates it from
// the catalog's pinned package with no question; with no release in the
// catalog the integration needs an update and stays as it is.
func TestCoreUpgradeUpdatesAnIntegrationBelowItsCoreBelow(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("integration packages are Windows x64")
	}
	catalog := NewCatalog()
	var earlier *IntegrationRelease
	for i, release := range catalog.IntegrationReleases {
		if release.UpgradeCode == "{8E0B8005-0E00-5720-9556-E5B984F15A96}" && release.Version == "0.9.0" {
			earlier = &catalog.IntegrationReleases[i]
		}
	}
	if earlier == nil || earlier.CoreBelow != "0.9.1" {
		t.Fatalf("the catalog's 0.9.0 OpenCode entry: %+v", earlier)
	}
	installed, applied := "0.9.0", []DesktopIntegration{}
	restoreInstalled, restoreApply := installedIntegration, applyIntegrationUpdate
	t.Cleanup(func() { installedIntegration, applyIntegrationUpdate = restoreInstalled, restoreApply })
	installedIntegration = func(upgrade string) (string, string, bool, error) {
		return installed, "OpenAbstractions for OpenCode", upgrade == earlier.UpgradeCode, nil
	}
	applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
		applied = append(applied, p)
		return nil
	}

	if got := catalog.MaintainIntegrations(t.Context(), "0.9.0", nil); len(got) != 0 {
		t.Fatalf("core 0.9.0 keeps the 0.9.0 integration: %+v", got)
	}
	before := personFiles(t)
	got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if len(got) != 1 || !got[0].NeedsUpdate || got[0].Updated || len(applied) != 0 {
		t.Fatalf("with no 0.9.1 release the integration needs an update: %+v", got)
	}
	if after := personFiles(t); !maps.Equal(before, after) {
		t.Fatalf("the pass that leaves the integration waiting changed the person's rules, settings or records:\nbefore %v\nafter  %v", before, after)
	}
	next := IntegrationRelease{Version: "0.9.1", UpgradeCode: earlier.UpgradeCode, MinCore: "0.9.1",
		File: "integration-0.9.1.msi", SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"}
	if err := next.validate(); err != nil {
		t.Fatal(err)
	}
	catalog.IntegrationReleases = append(catalog.IntegrationReleases, next)
	got = catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if len(got) != 1 || !got[0].Updated || got[0].Target.Version != "0.9.1" || len(applied) != 1 ||
		applied[0].File != next.File || applied[0].SHA256 != next.SHA256 || applied[0].UpgradeCode != earlier.UpgradeCode ||
		!strings.HasSuffix(applied[0].URL, "/v0.9.1/integration-0.9.1.msi") || got[0].Title != "OpenAbstractions for OpenCode" {
		t.Fatalf("the core upgrade's update: %+v applied %+v", got, applied)
	}
	installed = "0.9.1"
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 0 {
		t.Fatalf("the updated integration stays: %+v", got)
	}
}

func TestReleaseWrittenIntegrationEntryUpdatesThroughTheCatalogRead(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "integration_catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog Catalog
	if err := projectAdopterAssets(&catalog, "windows", "amd64", data); err != nil {
		t.Fatalf("the release-written catalog: %v", err)
	}
	restoreInstalled, restoreApply := installedIntegration, applyIntegrationUpdate
	t.Cleanup(func() { installedIntegration, applyIntegrationUpdate = restoreInstalled, restoreApply })
	installedIntegration = func(code string) (string, string, bool, error) {
		return "0.9.0", "Integration", code == "{8E0B8005-0E00-5720-9556-E5B984F15A96}", nil
	}
	var applied []DesktopIntegration
	applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
		applied = append(applied, p)
		return nil
	}
	got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	want := "https://github.com/openabstractions/redist/releases/download/v0.9.1/OpenAbstractions-for-OpenCode-0.9.1.msi"
	if len(got) != 1 || !got[0].Updated || len(applied) != 1 || applied[0].URL != want || applied[0].Bytes <= 0 {
		t.Fatalf("core 0.9.1 updates the 0.9.0 integration to the release-written entry: %+v %+v", got, applied)
	}
}

// The Panel offers Update only when the catalog holds the release that
// replaces the installed integration; with none, the button would do nothing.
// The compiled catalog marks a released ComfyUI extension as needing an
// update once core reaches 0.9.1, so the core upgrade replaces its connector.
func TestCoreUpgradeMarksTheReleasedComfyUIExtensionStale(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("integration packages are Windows x64")
	}
	const comfy = "{E850FD30-7D24-59C1-8625-AD2F515808B9}"
	catalog := NewCatalog()
	for _, installed := range []string{"0.8.0", "0.8.1"} {
		if _, needed := IntegrationUpdate(catalog.IntegrationReleases, comfy, installed, installed); needed {
			t.Fatalf("ComfyUI %s works with its own core", installed)
		}
		if _, needed := IntegrationUpdate(catalog.IntegrationReleases, comfy, installed, "0.9.1"); !needed {
			t.Fatalf("ComfyUI %s needs an update on core 0.9.1", installed)
		}
	}
	restore := installedIntegration
	t.Cleanup(func() { installedIntegration = restore })
	installedIntegration = func(upgrade string) (string, string, bool, error) {
		return "0.8.1", "ComfyUI integration", upgrade == comfy, nil
	}
	got := catalog.PendingIntegrationUpdates(t.Context(), "0.9.1")
	if len(got) != 1 || got[0].App != "comfyui" || !got[0].NeedsUpdate || got[0].Target != nil {
		t.Fatalf("the pending ComfyUI update: %+v", got)
	}
}

func TestIntegrationUpdateIsReadyOnlyWithARelease(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("integration packages are Windows x64")
	}
	catalog := NewCatalog()
	const upgrade = "{8E0B8005-0E00-5720-9556-E5B984F15A96}"
	restoreInstalled := installedIntegration
	t.Cleanup(func() { installedIntegration = restoreInstalled })
	installedIntegration = func(code string) (string, string, bool, error) {
		return "0.9.0", "OpenAbstractions for OpenCode", code == upgrade, nil
	}
	got := catalog.PendingIntegrationUpdates(t.Context(), "0.9.1")
	if len(got) != 1 || !got[0].NeedsUpdate || got[0].Ready() {
		t.Fatalf("with no 0.9.1 release the update is not ready: %+v", got)
	}
	catalog.IntegrationReleases = append(catalog.IntegrationReleases, IntegrationRelease{Version: "0.9.1", UpgradeCode: upgrade, MinCore: "0.9.1",
		File: "integration-0.9.1.msi", SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"})
	if got := catalog.PendingIntegrationUpdates(t.Context(), "0.9.1"); len(got) != 1 || !got[0].Ready() {
		t.Fatalf("with the 0.9.1 release the update is ready: %+v", got)
	}
}

// A pass that stops midway leaves the installed release and nothing else: the
// reading stays true and no file records it. The next pass's update makes the
// reading false.
func TestPassThatStopsLeavesNothingBehind(t *testing.T) {
	home := t.TempDir()
	for _, name := range []string{"LOCALAPPDATA", "APPDATA", "ProgramData", "HOME", "XDG_STATE_HOME"} {
		t.Setenv(name, home)
	}
	code := "{E850FD30-7D24-59C1-8625-AD2F515808B9}"
	catalog := Catalog{IntegrationReleases: []IntegrationRelease{
		{UpgradeCode: code, App: "comfyui", Version: "0.8.1", MinCore: "0.8.1", CoreBelow: "0.9.1"},
		{UpgradeCode: code, App: "comfyui", Version: "0.9.1", MinCore: "0.9.1", File: "integration-0.9.1.msi",
			SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"},
	}}
	installed := "0.8.1"
	restoreInstalled, restoreApply := installedIntegration, applyIntegrationUpdate
	t.Cleanup(func() { installedIntegration, applyIntegrationUpdate = restoreInstalled, restoreApply })
	installedIntegration = func(upgrade string) (string, string, bool, error) {
		return installed, "OpenAbstractions for ComfyUI", upgrade == code, nil
	}
	applyIntegrationUpdate = func(ctx context.Context, p DesktopIntegration, _ Transfer) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		installed = "0.9.1"
		return nil
	}

	stopped, stop := context.WithCancel(t.Context())
	stop()
	if got := catalog.MaintainIntegrations(stopped, "0.9.1", nil); len(got) != 1 || got[0].Updated || !got[0].NeedsUpdate {
		t.Fatalf("a stopped pass: %+v", got)
	}
	if got := catalog.PendingIntegrationUpdates(t.Context(), "0.9.1"); len(got) != 1 || got[0].App != "comfyui" {
		t.Fatalf("after a stopped pass the integration still waits for its update: %+v", got)
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatalf("a stopped pass wrote %d entries (%v)", len(entries), err)
	}
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 1 || !got[0].Updated {
		t.Fatalf("the next pass: %+v", got)
	}
	if got := catalog.PendingIntegrationUpdates(t.Context(), "0.9.1"); len(got) != 0 {
		t.Fatalf("after the update nothing waits: %+v", got)
	}
}

// A helper an earlier core placed in the account, with no package record,
// counts as its integration installed: the pass installs the release that
// replaces it, for every agent with a release table row.
func TestCopyPlacedByEarlierCoreCountsAsInstalled(t *testing.T) {
	code := "{8E0B8005-0E00-5720-9556-E5B984F15A96}"
	for _, app := range []AppID{"opencode", "codex", "claude"} {
		t.Run(string(app), func(t *testing.T) {
			catalog := Catalog{IntegrationReleases: []IntegrationRelease{
				{UpgradeCode: code, App: app, Version: "0.9.0", MinCore: "0.9.0", CoreBelow: "0.9.1", Title: "Agent"},
				{UpgradeCode: code, App: app, Version: "0.9.1", MinCore: "0.9.1", File: "integration-0.9.1.msi",
					SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"},
			}}
			var applied []DesktopIntegration
			placedApp := AppID("")
			restoreInstalled, restorePlaced, restoreApply := installedIntegration, placedIntegration, applyIntegrationUpdate
			t.Cleanup(func() {
				installedIntegration, placedIntegration, applyIntegrationUpdate = restoreInstalled, restorePlaced, restoreApply
			})
			installedIntegration = func(string) (string, string, bool, error) { return "", "", false, nil }
			placedIntegration = func(_ context.Context, name string) (string, bool, error) {
				placedApp = AppID(name)
				return releases.PlacedRelease, true, nil
			}
			applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
				applied = append(applied, p)
				return nil
			}
			got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
			if len(got) != 1 || !got[0].Updated || got[0].Installed != releases.PlacedRelease || placedApp != app ||
				len(applied) != 1 || applied[0].File != "integration-0.9.1.msi" || got[0].Title != "OpenAbstractions for Agent" {
				t.Fatalf("the pass over a placed copy: %+v applied %+v (read %s)", got, applied, placedApp)
			}
		})
	}
}

// personFiles is every file under the test's per-user folders, where the
// app's rules, settings and config namespace are kept, with its SHA-256.
func personFiles(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(testPerson, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		files[path] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A preview build of the release's own version is another release: the
// pass installs the release's package over it once, and the next pass finds
// nothing to do, for a per-account and a machine package alike.
func TestPassReplacesAnotherBuildOnceAndTheSecondPassDoesNothing(t *testing.T) {
	const upgrade, release, preview = "{8E0B8005-0E00-5720-9556-E5B984F15A96}", "{11111111-2222-3333-4444-555555555555}", "{99999999-2222-3333-4444-555555555555}"
	standInMachineInstall(t)
	for _, machine := range []bool{false, true} {
		catalog := Catalog{IntegrationReleases: []IntegrationRelease{{UpgradeCode: upgrade, App: "opencode", Version: "0.9.1", MinCore: "0.9.1",
			Machine: machine, File: "integration-0.9.1.msi", SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: release}}}
		product := preview
		var applied []DesktopIntegration
		restoreInstalled, restoreProduct, restoreApply, restorePerUser := installedIntegration, installedProduct, applyIntegrationUpdate, perUserIntegration
		installedIntegration = func(code string) (string, string, bool, error) {
			return "0.9.1", "OpenAbstractions for OpenCode", code == upgrade, nil
		}
		installedProduct = func(string) (string, error) { return product, nil }
		perUserIntegration = func(string) (bool, error) { return false, nil }
		applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
			applied = append(applied, p)
			product = p.ProductCode
			return nil
		}
		first := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
		second := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
		installedIntegration, installedProduct, applyIntegrationUpdate, perUserIntegration = restoreInstalled, restoreProduct, restoreApply, restorePerUser
		if len(first) != 1 || !first[0].Rebuild || !first[0].Updated || first[0].NeedsUpdate || len(applied) != 1 || applied[0].ProductCode != release {
			t.Fatalf("the first pass over a preview build: %+v applied %+v", first, applied)
		}
		if len(second) != 0 || len(applied) != 1 {
			t.Fatalf("the second pass did something: %+v applied %+v", second, applied)
		}
	}
}
