package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A machine package comes from the folder Setup ran from only with the
// installed list's size and SHA-256 and the installed copy's publisher; the
// elevated side takes from the stage only the files the installed list
// names, copies each into the machine packages folder against its pin and
// installs it from there.
func TestMachinePackageFromBesideSetupIsCheckedOnBothSides(t *testing.T) {
	body := []byte("OpenAbstractions for OpenCode 0.9.0")
	sum := sha256.Sum256(body)
	name := "OpenAbstractions-for-OpenCode-0.9.0.msi"
	release := IntegrationRelease{UpgradeCode: "{5398016C-A419-5C60-8151-15896AF6A312}", App: "opencode", Version: "0.9.0", MinCore: "0.9.0",
		Machine: true, File: name, SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(body)), ProductCode: "{11111111-2222-3333-4444-555555555555}"}
	p := Catalog{}.integrationPackage(release, "OpenAbstractions for OpenCode")

	setupFolder, stage, packages := t.TempDir(), t.TempDir(), t.TempDir()
	restoreSource, restoreFolder, restoreSigner, restoreCopy, restoreRows, restoreInstalled, restoreProduct, restoreApply :=
		SetupSourceFolder, machinePackagesFolder, installedPackageSigner, installedCopySigner, installedIntegrationRows, installedIntegration, installedProduct, applyIntegrationUpdate
	t.Cleanup(func() {
		SetupSourceFolder, machinePackagesFolder, installedPackageSigner, installedCopySigner, installedIntegrationRows, installedIntegration, installedProduct, applyIntegrationUpdate =
			restoreSource, restoreFolder, restoreSigner, restoreCopy, restoreRows, restoreInstalled, restoreProduct, restoreApply
	})
	SetupSourceFolder = setupFolder
	machinePackagesFolder = func() string { return "" }
	installedPackageSigner = func(string) (string, bool) { return "Publisher", true }
	candidate := "Publisher"
	installedCopySigner = func(string) (string, bool) { return candidate, true }

	if err := stageMachineUpdate(t.Context(), p, nil, stage); err == nil {
		t.Fatal("a package with no file beside Setup and no download was staged")
	}
	if err := os.WriteFile(filepath.Join(setupFolder, name), []byte(strings.Repeat("x", len(body))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := stageMachineUpdate(t.Context(), p, nil, stage); err == nil {
		t.Fatal("a file beside Setup with other bytes was staged")
	}
	// A test version keeps its packages in the subfolder packages beside Setup.
	if err := os.Mkdir(filepath.Join(setupFolder, "packages"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(setupFolder, "packages", name), body, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate = "Other"
	if err := stageMachineUpdate(t.Context(), p, nil, stage); err == nil {
		t.Fatal("a package of another publisher was staged")
	}
	candidate = "Publisher"
	if err := stageMachineUpdate(t.Context(), p, nil, stage); err != nil {
		t.Fatalf("the pinned package beside Setup was not staged: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage, "OpenAbstractions-for-Other-0.9.1.msi"), body, 0o600); err != nil {
		t.Fatal(err)
	}

	SetupSourceFolder = ""
	machinePackagesFolder = func() string { return packages }
	installedIntegrationRows = func() ([]IntegrationRelease, bool) { return []IntegrationRelease{release}, true }
	installedIntegration = func(code string) (string, string, bool, error) {
		return "0.9.0", "OpenAbstractions for OpenCode", code == release.UpgradeCode, nil
	}
	installedProduct = func(string) (string, error) { return "{99999999-2222-3333-4444-555555555555}", nil }
	var applied []DesktopIntegration
	applyIntegrationUpdate = func(_ context.Context, p DesktopIntegration, _ Transfer) error {
		applied = append(applied, p)
		return nil
	}
	if err := InstallStagedMachinePackages(t.Context(), stage, Catalog{}); err != nil {
		t.Fatalf("the elevated install: %v", err)
	}
	if len(applied) != 1 || applied[0].File != name || applied[0].Machine || !applied[0].Elevated {
		t.Fatalf("the elevated side installed %+v", applied)
	}
	if got, err := os.ReadFile(filepath.Join(packages, name)); err != nil || string(got) != string(body) {
		t.Fatalf("the machine packages folder holds %q, %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(packages, "OpenAbstractions-for-Other-0.9.1.msi")); err == nil {
		t.Fatal("the elevated side copied a file the list does not name")
	}

	// An open app keeps its package on both sides until the next pass.
	restoreRunning, restoreStage, restorePerUser := integrationHostRunning, stageMachinePackage, perUserIntegration
	t.Cleanup(func() {
		integrationHostRunning, stageMachinePackage, perUserIntegration = restoreRunning, restoreStage, restorePerUser
	})
	integrationHostRunning = func(DesktopIntegration) (bool, error) { return true, nil }
	perUserIntegration = func(string) (bool, error) { return false, nil }
	hosts := Catalog{}.WithDeclaredHosts(map[AppID]OfficialProgram{release.App: {LocalAppData: "Programs/opencode/OpenCode.exe"}})
	applied = nil
	if err := InstallStagedMachinePackages(t.Context(), stage, hosts); !errors.Is(err, ErrDesktopIntegrationRunning) || len(applied) != 0 {
		t.Fatalf("the elevated side replaced the package of an open app: %v, %+v", err, applied)
	}
	staged := 0
	stageMachinePackage = func(context.Context, DesktopIntegration, Transfer, string) error { staged++; return nil }
	hosts.IntegrationReleases = []IntegrationRelease{release}
	results := hosts.MaintainIntegrations(t.Context(), "0.9.1", nil)
	if staged != 0 || len(results) != 1 || !errors.Is(results[0].Err, ErrDesktopIntegrationRunning) || results[0].NeedsUpdate == results[0].Rebuild || results[0].Updated {
		t.Fatalf("the account's pass staged the package of an open app: staged %d, %+v", staged, results)
	}
	// A package that replaces no file of its app updates while it is open.
	hosts.IntegrationReleases[0].KeepsHostFiles = true
	if results := hosts.MaintainIntegrations(t.Context(), "0.9.1", nil); staged != 1 || len(results) != 1 || errors.Is(results[0].Err, ErrDesktopIntegrationRunning) {
		t.Fatalf("a package that keeps its app's files waited for the open app: staged %d, %+v", staged, results)
	}
	release.KeepsHostFiles = true
	installedIntegrationRows = func() ([]IntegrationRelease, bool) { return []IntegrationRelease{release}, true }
	applied = nil
	if err := InstallStagedMachinePackages(t.Context(), stage, hosts); err != nil || len(applied) != 1 {
		t.Fatalf("the elevated side kept a package that keeps its app's files from an open app: %v, %+v", err, applied)
	}
}
