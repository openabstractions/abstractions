//go:build windows

package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// writeInstallRecord writes the installer's connect.json in folder.
func writeInstallRecord(t *testing.T, folder string, r integrationInstall) {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, integrationInstallFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// turnedOffInstall places the integration with install "A" by installedBy,
// discovers it, and turns it off as the person does on the Apps page.
func turnedOffInstall(t *testing.T, installedBy func(*unsignedRun) string) (*unsignedRun, string) {
	t.Helper()
	run, root := newIntegrationRun(t)
	run.d.takeOverName = run.f.a.rights.takeOverName
	folder := placeIntegration(t, run, root)
	writeInstallRecord(t, folder, integrationInstall{Format: 3, Program: run.program, Install: "A", InstalledBy: installedBy(run)})
	run.d.discoverIntegrations(run.ctx)
	entry, _, ok := run.entry()
	if !ok {
		t.Fatal("the installed integration is not registered")
	}
	run.d.operator = func(program string) bool { return samePrograms(program, run.f.panel.Program) }
	off := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, func() error { return nil })
	if off.Outcome != applications.OutcomeApplied {
		t.Fatalf("Turn off: %+v", off)
	}
	all, err := run.d.v3.readRemovals(run.ctx)
	if err != nil || len(all.Removals) != 1 || all.Removals[0].Install != "A" {
		t.Fatalf("the Turn off record does not name its install: %+v, %v", all, err)
	}
	return run, folder
}

// A repair or an upgrade keeps the install, so the app stays off.
func TestTurnOffSurvivesRepairAndUpgrade(t *testing.T) {
	run, folder := turnedOffInstall(t, owner)
	writeUnsignedImage(t, run.program, "ComfyUI", false)
	writeInstallRecord(t, folder, integrationInstall{Format: 3, Program: run.program, Install: "A", InstalledBy: run.d.owner})
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); ok {
		t.Fatal("a repair turned the app on again")
	}
}

// A new install turns the app on again only in the account that ran its
// installer; another account's Turn off stays.
func TestReinstallTurnsOnOnlyTheInstallingAccount(t *testing.T) {
	t.Run("another account installed it", func(t *testing.T) {
		run, folder := turnedOffInstall(t, owner)
		writeInstallRecord(t, folder, integrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: "S-1-5-21-1-2-3-4242"})
		run.d.discoverIntegrations(run.ctx)
		if _, _, ok := run.entry(); ok {
			t.Fatal("another account's new install turned the app on here")
		}
	})
	t.Run("an IT tool installed it", func(t *testing.T) {
		run, folder := turnedOffInstall(t, owner)
		writeInstallRecord(t, folder, integrationInstall{Format: 3, Program: run.program, Install: "B"})
		run.d.discoverIntegrations(run.ctx)
		if _, _, ok := run.entry(); ok {
			t.Fatal("an IT tool's new install turned the app on in an account that turned it off")
		}
	})
	t.Run("this account installed it", func(t *testing.T) {
		run, folder := turnedOffInstall(t, owner)
		writeInstallRecord(t, folder, integrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: run.d.owner})
		run.d.discoverIntegrations(run.ctx)
		if _, _, ok := run.entry(); !ok {
			all, _ := run.d.v3.readRemovals(run.ctx)
			t.Fatalf("this account's new install left the app off; owner %q, removals %+v", run.d.owner, all)
		}
		if all, err := run.d.v3.readRemovals(run.ctx); err != nil || len(all.Removals) != 0 {
			t.Fatalf("the old Turn off record stays: %+v, %v", all, err)
		}
	})
}

// A format 2 record names its account as the installer.
func TestInstallRecordFormatTwoReadsItsAccountAsInstaller(t *testing.T) {
	folder := t.TempDir()
	if err := os.WriteFile(filepath.Join(folder, integrationInstallFile), []byte(`{"format":2,"program":"C:\\x.exe","account":"S-1-5-21-9"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, ok := readIntegrationInstall(folder, true)
	if !ok || r.InstalledBy != "S-1-5-21-9" || r.Install != "" {
		t.Fatalf("format 2: %+v, %v", r, ok)
	}
	if _, ok := readIntegrationInstall(folder, false); ok {
		t.Fatal("an account's own integrations root named an install")
	}
}

// owner is the account the test runtime serves.
func owner(run *unsignedRun) string { return run.d.owner }

// A Turn off made before installs carried an id, as on 0.9.0, stays off
// when the first install record with an id arrives.
func TestTurnOffWithoutInstallIDSurvivesTheFirstFormatThreeRecord(t *testing.T) {
	run, folder := turnedOffInstall(t, owner)
	if err := run.d.v3.editRemovals(run.ctx, func(all *applicationRemovals) error {
		all.Removals[0].Install = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	writeInstallRecord(t, folder, integrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: run.d.owner})
	run.d.discoverIntegrations(run.ctx)
	if _, _, ok := run.entry(); ok {
		t.Fatal("an upgrade turned on an app the person turned off before installs carried an id")
	}
}

// Uninstalling a turned-off app takes its Turn off record, so a later
// install is not kept off by it.
func TestUninstallTakesATurnedOffAppsRecord(t *testing.T) {
	run, folder := turnedOffInstall(t, owner)
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	run.d.discoverIntegrations(run.ctx)
	if all, err := run.d.v3.readRemovals(run.ctx); err != nil || len(all.Removals) != 0 {
		t.Fatalf("the uninstalled app's Turn off record stays: %+v, %v", all, err)
	}
}

// Two discovery passes at once, as a Turn on and the follow of the
// integration roots, register the app once.
func TestTwoDiscoveryPassesAtOnceRegisterOnce(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	done := make(chan struct{})
	for range 2 {
		go func() {
			defer func() { done <- struct{}{} }()
			run.d.discoverIntegrations(run.ctx)
		}()
	}
	<-done
	<-done
	if _, _, ok := run.entry(); !ok {
		t.Fatal("the app is not registered after two passes at once")
	}
	count := 0
	for _, program := range run.d.registeredPrograms(run.ctx) {
		if samePrograms(program, run.program) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("the program holds %d registrations", count)
	}
}
