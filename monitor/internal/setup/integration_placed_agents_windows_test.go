package setup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// A person comes from 0.9.0 with Claude and Codex connected: 0.9.0 placed
// each helper as %APPDATA%\OpenAbstractions\setup\agent-integrations\<helper>
// and enrolled it there. With this build's own catalog each copy counts as
// its integration installed, reads as "OpenAbstractions for <App>", and
// waits for the package of the release that replaces it. A failed install
// leaves the copy where it is, writes no package note and tries again.
func TestEarlierCoreAgentCopiesCountUnderTheBuildCatalog(t *testing.T) {
	t.Setenv("APPDATA", t.TempDir())
	config, err := layout.SetupConfig()
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(config, "agent-integrations")
	if err := privatedir.Ensure(folder); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, app := range []string{"claude", "codex"} {
		entry, _ := integrations.Named(app)
		paths[integrations.HelperBase(entry, "windows")] = filepath.Join(folder, integrations.HelperImage(entry, "windows"))
		if err := os.WriteFile(paths[integrations.HelperBase(entry, "windows")], body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	savedInstalled, savedPlaced, savedApply, savedEnrollment := installedIntegration, placedIntegration, applyIntegrationUpdate, AgentEnrollment
	t.Cleanup(func() {
		installedIntegration, placedIntegration, applyIntegrationUpdate, AgentEnrollment = savedInstalled, savedPlaced, savedApply, savedEnrollment
	})
	AgentEnrollment = func(_ context.Context, application string) (string, bool, error) {
		return paths[application], true, nil
	}
	placedIntegration = func(ctx context.Context, app string) (string, bool, error) {
		return releases.PlacedEnrolled(AgentEnrollment)(ctx, app)
	}
	installedIntegration = func(string) (string, string, bool, error) { return "", "", false, nil }

	catalog := NewCatalog()
	titles := map[AppID]string{}
	for _, result := range catalog.PendingIntegrationUpdates(t.Context(), "0.9.1") {
		if result.Installed == releases.PlacedRelease && result.NeedsUpdate {
			titles[result.App] = result.Title
		}
	}
	if titles["claude"] != "OpenAbstractions for Claude" || titles["codex"] != "OpenAbstractions for Codex" {
		t.Fatalf("the build catalog's reading of 0.9.0's helper copies: %v", titles)
	}

	// The release step adds the pinned package of the same release.
	for i, release := range append([]IntegrationRelease(nil), catalog.IntegrationReleases...) {
		if (release.App == "claude" || release.App == "codex") && release.Version == "0.9.0" {
			catalog.IntegrationReleases = append(catalog.IntegrationReleases, IntegrationRelease{
				UpgradeCode: release.UpgradeCode, App: release.App, Version: "0.9.1", MinCore: "0.9.1", Title: release.Title,
				File: "OpenAbstractions-for-" + release.Title + "-0.9.1.msi", SHA256: strings.Repeat("a", 64), Bytes: 4096,
				ProductCode: "{11111111-2222-3333-4444-55555555555" + string(rune('0'+i%10)) + "}"})
		}
	}
	applyIntegrationUpdate = func(context.Context, DesktopIntegration, Transfer) error {
		return errors.New("the package did not arrive")
	}
	failed := map[AppID]bool{}
	for _, result := range catalog.MaintainIntegrations(t.Context(), "0.9.1", nil) {
		if result.Target != nil && result.Target.Version == "0.9.1" && result.NeedsUpdate && result.Err != nil {
			failed[result.App] = true
		}
	}
	if !failed["claude"] || !failed["codex"] {
		t.Fatalf("the failed pass did not aim at the 0.9.1 packages: %v", failed)
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("a failed install moved the copy that serves the chats: %v", err)
		}
		if _, err := os.Lstat(path + ".packaged"); !os.IsNotExist(err) {
			t.Fatalf("a failed install wrote the package note: %v", err)
		}
	}
	for _, result := range catalog.PendingIntegrationUpdates(t.Context(), "0.9.1") {
		delete(failed, result.App)
	}
	if len(failed) != 0 {
		t.Fatalf("after the failed pass a copy no longer counts: %v", failed)
	}

	// The real packages install per machine: the pass installs each with
	// Windows Installer's administrator question.
	tried := 0
	applyIntegrationUpdate = func(context.Context, DesktopIntegration, Transfer) error { tried++; return nil }
	restorePerUser := perUserIntegration
	standInMachineInstall(t)
	perUserIntegration = func(string) (bool, error) { return false, nil }
	t.Cleanup(func() { perUserIntegration = restorePerUser })
	for i := range catalog.IntegrationReleases {
		if catalog.IntegrationReleases[i].File != "" && (catalog.IntegrationReleases[i].App == "claude" || catalog.IntegrationReleases[i].App == "codex") {
			catalog.IntegrationReleases[i].Machine = true
		}
	}
	left := map[AppID]bool{}
	for _, result := range catalog.MaintainIntegrations(t.Context(), "0.9.1", nil) {
		if result.Updated {
			left[result.App] = true
		}
	}
	if tried == 0 || !left["claude"] || !left["codex"] {
		t.Fatalf("the pass tried %d installs of machine packages; updated: %v", tried, left)
	}
	for _, path := range paths {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("the pass moved the copy: %v", err)
		}
	}
}
