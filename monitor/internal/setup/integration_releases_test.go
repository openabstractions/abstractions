package setup

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
	got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if len(got) != 1 || !got[0].NeedsUpdate || got[0].Updated || len(applied) != 0 {
		t.Fatalf("with no 0.9.1 release the integration needs an update: %+v", got)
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
	installedIntegration = func(string) (string, string, bool, error) { return "0.9.0", "Integration", true, nil }
	var applied []DesktopIntegration
	applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
		applied = append(applied, p)
		return nil
	}
	got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	want := "https://github.com/openabstractions/redist/releases/download/v0.9.1/integration-8E0B8005-0E00-5720-9556-E5B984F15A96-0.9.1.msi"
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
	got := catalog.PendingIntegrationUpdates("0.9.1")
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
	got := catalog.PendingIntegrationUpdates("0.9.1")
	if len(got) != 1 || !got[0].NeedsUpdate || got[0].Ready() {
		t.Fatalf("with no 0.9.1 release the update is not ready: %+v", got)
	}
	catalog.IntegrationReleases = append(catalog.IntegrationReleases, IntegrationRelease{Version: "0.9.1", UpgradeCode: upgrade, MinCore: "0.9.1",
		File: "integration-0.9.1.msi", SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"})
	if got := catalog.PendingIntegrationUpdates("0.9.1"); len(got) != 1 || !got[0].Ready() {
		t.Fatalf("with the 0.9.1 release the update is ready: %+v", got)
	}
}
