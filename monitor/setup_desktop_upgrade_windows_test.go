package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func TestDesktopUpgradeRecoveryOnlyRetriesPendingRefusals(t *testing.T) {
	var delay time.Duration
	for _, minutes := range []time.Duration{2, 3, 5, 9, 17, 33, 65, 65} {
		delay = desktopUpgradeRecoveryDelay(delay, true, nil)
		if delay != minutes*time.Minute {
			t.Fatalf("recovery delay %v, want %v", delay, minutes*time.Minute)
		}
	}
	if desktopUpgradeRecoveryDelay(delay, false, nil) != 0 ||
		desktopUpgradeRecoveryDelay(delay, true, os.ErrNotExist) != 0 {
		t.Fatal("recovery timer outlived its staged refusal")
	}
}

func TestInstallerDesktopUpgradeDeferModeAppliesAtOnceWhenOpenCodeIsClosed(t *testing.T) {
	read, verify, readKeep, readBusy := readCatalogDesktopPackage, verifyCatalogDesktopHost, desktopUpgradeKept, desktopUpgradeBusy
	apply, stage := applyKeptDesktopUpgrade, stageDesktopUpgrade
	t.Cleanup(func() {
		readCatalogDesktopPackage, verifyCatalogDesktopHost, desktopUpgradeKept, desktopUpgradeBusy = read, verify, readKeep, readBusy
		applyKeptDesktopUpgrade, stageDesktopUpgrade = apply, stage
	})
	readCatalogDesktopPackage = func(setup.DesktopIntegration) (string, error) { return "update", nil }
	verifyCatalogDesktopHost = func(setup.OfficialProgram) error { return nil }
	desktopUpgradeKept = func(context.Context, *servicePanel, setup.DesktopIntegration) (bool, error) { return true, nil }
	desktopUpgradeBusy = func(setup.DesktopIntegration) (bool, error) { return false, nil }
	stageDesktopUpgrade = func(setup.DesktopIntegration, context.Context, string, setup.Transfer) error {
		t.Fatal("a closed OpenCode gets the update at once, never a staged copy")
		return nil
	}
	applied := 0
	applyKeptDesktopUpgrade = func(_ setup.DesktopIntegration, ctx context.Context, _ setup.Transfer, keep func(context.Context) error) error {
		applied++
		return keep(ctx)
	}
	pin := &setup.DesktopIntegration{App: setup.OpenCode, Title: "OpenCode", File: "opencode-0.8.0.msi", SHA256: "00",
		Host: &setup.OfficialProgram{LocalAppData: "Programs/opencode/OpenCode.exe"}}
	config := filepath.Join(t.TempDir(), "setup")
	p := &servicePanel{appActivity: applicationActivityLog{path: filepath.Join(config, "activity.json")}}
	if got := p.upgradeDesktopIntegration(t.Context(), pin, config, desktopUpgradeDefer); got != desktopUpgradeSettled || applied != 1 {
		t.Fatalf("defer mode returned %d after %d applies, want settled after 1", got, applied)
	}
	if lines := p.appActivity.lines(); len(lines) != 1 || lines[0].Outcome != "Updated" {
		t.Fatalf("activity: %+v", lines)
	}
}

func TestInstallerDesktopUpgradeDefersTheVerifiedPackageUntilOpenCodeCloses(t *testing.T) {
	busy, kept, action := true, true, "update"
	read, verify, readKeep, readBusy := readCatalogDesktopPackage, verifyCatalogDesktopHost, desktopUpgradeKept, desktopUpgradeBusy
	apply, resume, local := applyKeptDesktopUpgrade, applyStagedDesktopUpgrade, setup.LocalPackageFolder
	t.Cleanup(func() {
		readCatalogDesktopPackage, verifyCatalogDesktopHost, desktopUpgradeKept, desktopUpgradeBusy = read, verify, readKeep, readBusy
		applyKeptDesktopUpgrade, applyStagedDesktopUpgrade, setup.LocalPackageFolder = apply, resume, local
	})
	setup.LocalPackageFolder = t.TempDir()
	readCatalogDesktopPackage = func(setup.DesktopIntegration) (string, error) { return action, nil }
	verifyCatalogDesktopHost = func(setup.OfficialProgram) error { return nil }
	desktopUpgradeKept = func(context.Context, *servicePanel, setup.DesktopIntegration) (bool, error) { return kept, nil }
	desktopUpgradeBusy = func(setup.DesktopIntegration) (bool, error) { return busy, nil }
	applyKeptDesktopUpgrade = func(setup.DesktopIntegration, context.Context, setup.Transfer, func(context.Context) error) error {
		t.Fatal("a busy fixture must not run Windows Installer")
		return nil
	}
	body := []byte("inert exact OpenCode MSI bytes")
	pin := &setup.DesktopIntegration{App: setup.OpenCode, Title: "OpenCode", File: "opencode-0.8.0.msi",
		URL:    "https://github.com/openabstractions/redist/releases/download/v0.8.0/opencode-0.8.0.msi",
		SHA256: fmt.Sprintf("%x", sha256.Sum256(body)), Bytes: int64(len(body)), Host: &setup.OfficialProgram{LocalAppData: "Programs/opencode/OpenCode.exe"}}
	source := filepath.Join(setup.LocalPackageFolder, pin.File)
	config := filepath.Join(t.TempDir(), "setup")
	if err := os.WriteFile(source, body, 0600); err != nil {
		t.Fatal(err)
	}
	p := &servicePanel{appActivity: applicationActivityLog{path: filepath.Join(config, "activity.json")}}
	run := func(mode desktopUpgradeMode, want int) {
		t.Helper()
		if got := p.upgradeDesktopIntegration(t.Context(), pin, config, mode); got != want {
			t.Fatalf("mode %d returned %d, want %d", mode, got, want)
		}
	}
	resumed := 0
	applyStagedDesktopUpgrade = func(candidate setup.DesktopIntegration, ctx context.Context, dir string, keep func(context.Context) error) error {
		if candidate.SHA256 != pin.SHA256 {
			t.Fatalf("changed integration pin: %v", candidate)
		}
		raw, err := os.ReadFile(filepath.Join(dir, candidate.File))
		if err != nil || !bytes.Equal(raw, body) {
			t.Fatalf("retained source = %q (%v)", raw, err)
		}
		resumed++
		return keep(ctx)
	}
	run(desktopUpgradeApply, desktopUpgradeRunning)
	run(desktopUpgradeDefer, desktopUpgradeLater)
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	run(desktopUpgradeResume, desktopUpgradeRunning)
	busy = false
	run(desktopUpgradeResume, desktopUpgradeSettled)
	run(desktopUpgradeResume, desktopUpgradeSettled)
	if resumed != 1 {
		t.Fatalf("deferred package applied %d times", resumed)
	}
	lines := p.appActivity.lines()
	if len(lines) != 2 || lines[0].Outcome != "Deferred" || lines[1].Outcome != "Updated" {
		t.Fatalf("activity: %+v", lines)
	}
	if err := os.WriteFile(source, body, 0600); err != nil {
		t.Fatal(err)
	}
	busy = true
	run(desktopUpgradeDefer, desktopUpgradeLater)
	kept = false
	run(desktopUpgradeResume, desktopUpgradeSettled)
	if resumed != 1 {
		t.Fatalf("an owner's disconnect applied the staged package")
	}
	kept, action = true, "install"
	run(desktopUpgradeApply, desktopUpgradeSettled)
	staged := filepath.Join(config, "deferred-desktop-integration-"+pin.SHA256, pin.File)
	if _, err := os.Stat(staged); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the cancelled staging file remains: %v", err)
	}
}

func TestStartupPassStagesTheListedUpdateOnce(t *testing.T) {
	read, verify, readKeep, readBusy := readCatalogDesktopPackage, verifyCatalogDesktopHost, desktopUpgradeKept, desktopUpgradeBusy
	stage, claim := stageDesktopUpgrade, claimDesktopUpgradeStart
	t.Cleanup(func() {
		readCatalogDesktopPackage, verifyCatalogDesktopHost, desktopUpgradeKept, desktopUpgradeBusy = read, verify, readKeep, readBusy
		stageDesktopUpgrade, claimDesktopUpgradeStart = stage, claim
	})
	action := "update"
	readCatalogDesktopPackage = func(setup.DesktopIntegration) (string, error) { return action, nil }
	verifyCatalogDesktopHost = func(setup.OfficialProgram) error { return nil }
	desktopUpgradeKept = func(context.Context, *servicePanel, setup.DesktopIntegration) (bool, error) { return true, nil }
	desktopUpgradeBusy = func(setup.DesktopIntegration) (bool, error) { return true, nil }
	claimDesktopUpgradeStart = func() (func(), bool, error) { return func() {}, true, nil }
	staged := 0
	stageDesktopUpgrade = func(pin setup.DesktopIntegration, _ context.Context, dir string, _ setup.Transfer) error {
		staged++
		if err := os.MkdirAll(dir, 0700); err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, pin.File), []byte("staged"), 0600)
	}
	pin := &setup.DesktopIntegration{App: setup.OpenCode, Title: "OpenCode", File: "opencode.msi", SHA256: "ab",
		Host: &setup.OfficialProgram{LocalAppData: "Programs/opencode/OpenCode.exe"}}
	config := t.TempDir()
	p := &servicePanel{appActivity: applicationActivityLog{path: filepath.Join(config, "activity.json")}}
	if got := startupDesktopUpgradePass(t.Context(), p, pin, config); got != desktopUpgradeLater || staged != 1 {
		t.Fatalf("first start: %d, staged %d", got, staged)
	}
	if got := startupDesktopUpgradePass(t.Context(), p, pin, config); got != desktopUpgradeLater || staged != 1 {
		t.Fatalf("second start: %d, staged %d", got, staged)
	}
	action = "install"
	if got := startupDesktopUpgradePass(t.Context(), p, pin, t.TempDir()); got != desktopUpgradeSettled || staged != 1 {
		t.Fatalf("no listed update: %d, staged %d", got, staged)
	}
}
