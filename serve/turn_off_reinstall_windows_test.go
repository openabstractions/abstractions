//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// heldInstall is an installed integration with install "A" whose place row
// the person's Turn off holds.
func heldInstall(t *testing.T) (*unsignedRun, string, enrollmentPlace) {
	t.Helper()
	run, root := newIntegrationRun(t)
	run.d.takeOverName = run.f.a.rights.takeOverName
	folder := placeIntegration(t, run, root)
	writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "A", InstalledBy: run.d.owner})
	run.discover(t)
	entry, _, ok := run.entry()
	if !ok {
		t.Fatal("the installed integration is not registered")
	}
	if !run.d.lock(run.ctx) {
		t.Fatal(run.ctx.Err())
	}
	kept, err := run.d.rememberEnrollmentPlaceLocked(run.ctx, "comfyui", run.d.owner, run.program, strings.Repeat("5a", 24), 100, nil)
	run.d.unlock()
	if err != nil {
		t.Fatal(err)
	}
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	if off := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, func() error { return nil }); off.Outcome != applications.OutcomeApplied {
		t.Fatalf("Turn off: %+v", off)
	}
	held := heldRow(t, run)
	if held == nil || held.Identity != kept.Identity || held.Install != "A" {
		t.Fatalf("Turn off did not hold the place with its install: %+v", held)
	}
	return run, folder, *held
}

func heldRow(t *testing.T, run *unsignedRun) *enrollmentPlace {
	t.Helper()
	places, err := enrollmentPlacesForTests(run.d.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range places {
		if p.Name == "comfyui" && p.held() {
			return &p
		}
	}
	return nil
}

// An uninstall and a new install end the identity Turn off held: discovery
// drops the held row with the Turn off record, and a Turn on of an install
// other than the held one gets a new identity.
func TestReinstallAfterTurnOffEndsIdentity(t *testing.T) {
	t.Run("uninstall", func(t *testing.T) {
		run, folder, _ := heldInstall(t)
		if err := os.RemoveAll(folder); err != nil {
			t.Fatal(err)
		}
		run.discover(t)
		if held := heldRow(t, run); held != nil {
			t.Fatalf("the uninstalled app's held place stays: %+v", held)
		}
	})
	t.Run("new install in this account", func(t *testing.T) {
		run, folder, _ := heldInstall(t)
		writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: run.d.owner})
		run.discover(t)
		if held := heldRow(t, run); held != nil {
			t.Fatalf("the reinstalled app's held place stays: %+v", held)
		}
	})
	t.Run("Turn on of another install", func(t *testing.T) {
		run, folder, held := heldInstall(t)
		writeInstallRecord(t, folder, oasetup.IntegrationInstall{Format: 3, Program: run.program, Install: "B", InstalledBy: "S-1-5-21-1-2-3-4242"})
		run.discover(t)
		all, err := run.d.v3.readRemovals(run.ctx)
		if err != nil || len(all.Removals) != 1 {
			t.Fatalf("the Turn off record: %+v %v", all, err)
		}
		if out, _ := run.d.clearRemoval(run.ctx, "comfyui", all.Removals[0].Revision); out.Outcome != applications.ConnectOutcomeApplied {
			t.Fatalf("Turn on of the removed row: %+v", out)
		}
		if !run.d.lock(run.ctx) {
			t.Fatal(run.ctx.Err())
		}
		got, err := run.d.rememberEnrollmentPlaceLocked(run.ctx, "comfyui", run.d.owner, identity.NormalizeSubjectProgram(run.program), strings.Repeat("6b", 24), time.Now().UnixMilli(), &placeTurnOn{image: true})
		run.d.unlock()
		if err != nil || got.Identity == held.Identity || got.held() {
			t.Fatalf("a Turn on of another install: %+v %v, held %+v", got, err, held)
		}
		if again := heldRow(t, run); again != nil {
			t.Fatalf("the held place stays beside the new identity: %+v", again)
		}
	})
}
