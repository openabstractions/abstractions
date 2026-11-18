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

// placedOpenCode places the test's own program where an earlier core placed
// OpenCode's helper in a fresh account, enrolled under that path, and wires
// the pass to read it, to a package record held in *installed and to the
// enrollment program held in the last answer.
func placedOpenCode(t *testing.T, installed *bool) (Catalog, string, *int, *string) {
	t.Setenv("APPDATA", t.TempDir())
	config, err := layout.SetupConfig()
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(config, "agent-integrations")
	if err := privatedir.Ensure(folder); err != nil {
		t.Fatal(err)
	}
	entry, _ := integrations.Named("opencode")
	path := filepath.Join(folder, integrations.HelperImage(entry, "windows"))
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	code := "{8E0B8005-0E00-5720-9556-E5B984F15A96}"
	catalog := Catalog{IntegrationReleases: []IntegrationRelease{
		{UpgradeCode: code, App: "opencode", Version: "0.9.0", MinCore: "0.9.0", CoreBelow: "0.9.1", Title: "OpenCode"},
		{UpgradeCode: code, App: "opencode", Version: "0.9.1", MinCore: "0.9.1", File: "integration-0.9.1.msi",
			SHA256: strings.Repeat("a", 64), Bytes: 4096, ProductCode: "{11111111-2222-3333-4444-555555555555}"},
	}}
	applied := new(int)
	program := new(string)
	*program = path
	savedInstalled, savedPlaced, savedApply, savedEnrollment := installedIntegration, placedIntegration, applyIntegrationUpdate, AgentEnrollment
	t.Cleanup(func() {
		installedIntegration, placedIntegration, applyIntegrationUpdate, AgentEnrollment = savedInstalled, savedPlaced, savedApply, savedEnrollment
	})
	AgentEnrollment = func(context.Context, string) (string, bool, error) { return *program, true, nil }
	placedIntegration = func(ctx context.Context, app string) (string, bool, error) {
		return releases.PlacedEnrolled(AgentEnrollment)(ctx, app)
	}
	installedIntegration = func(upgrade string) (string, string, bool, error) {
		if upgrade == code && *installed {
			return "0.9.1", "OpenAbstractions for OpenCode", true, nil
		}
		return "", "", false, nil
	}
	applyIntegrationUpdate = func(context.Context, DesktopIntegration, Transfer) error {
		*applied++
		*installed = true
		return nil
	}
	return catalog, path, applied, program
}

// The pass installs the package of a connected agent's placed copy and
// leaves the copy in place for the runtime's connect. A package the person
// removes then stays removed, also while the enrollment still names the copy.
func TestRemovedPackageBeforeTheMoveStaysRemoved(t *testing.T) {
	installed := false
	catalog, path, applied, _ := placedOpenCode(t, &installed)
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 1 || !got[0].Updated || *applied != 1 {
		t.Fatalf("the update over the placed copy: %+v (applied %d)", got, *applied)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the pass moved the copy the connection starts: %v", err)
	}
	installed = false
	for pass := 1; pass <= 2; pass++ {
		if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 0 || *applied != 1 {
			t.Fatalf("pass %d after the removal: %+v (applied %d)", pass, got, *applied)
		}
	}
}

// An update that fails leaves the placed copy counting, and the next pass
// installs the package.
func TestFailedUpdateTriesAgain(t *testing.T) {
	installed := false
	catalog, path, applied, _ := placedOpenCode(t, &installed)
	saved := applyIntegrationUpdate
	applyIntegrationUpdate = func(context.Context, DesktopIntegration, Transfer) error {
		return errors.New("the package did not arrive")
	}
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 1 || got[0].Updated {
		t.Fatalf("the failed pass: %+v", got)
	}
	applyIntegrationUpdate = saved
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 1 || !got[0].Updated || *applied != 1 {
		t.Fatalf("the next pass: %+v (applied %d)", got, *applied)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the copy moved: %v", err)
	}
}

// A pass that stops before the package is installed leaves the copy
// counting. A pass that finds the package installed and no note writes it,
// and a removed package then stays removed.
func TestStoppedInstallKeepsTheCopyCounting(t *testing.T) {
	installed := false
	catalog, path, applied, _ := placedOpenCode(t, &installed)
	saved := applyIntegrationUpdate
	applyIntegrationUpdate = func(context.Context, DesktopIntegration, Transfer) error { return context.Canceled }
	catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	applyIntegrationUpdate = saved
	if got := catalog.PendingIntegrationUpdates(t.Context(), "0.9.1"); len(got) != 1 || !got[0].Ready() {
		t.Fatalf("after the stopped pass the copy no longer counts: %+v", got)
	}
	installed = true
	if _, err := os.Lstat(path + ".packaged"); !os.IsNotExist(err) {
		t.Fatalf("a note stands before any pass saw the package: %v", err)
	}
	catalog.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if _, err := os.Lstat(path + ".packaged"); err != nil {
		t.Fatalf("the pass that saw the package wrote no note: %v", err)
	}
	installed = false
	if got := catalog.MaintainIntegrations(t.Context(), "0.9.1", nil); len(got) != 0 || *applied != 0 {
		t.Fatalf("after the removal: %+v (applied %d)", got, *applied)
	}
}
