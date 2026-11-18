package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Setup uses a held copy of the pinned file where it lies, also in a
// folder other accounts can write, as on a second drive or a NAS: nothing
// is downloaded again, and the load proves the file.
func TestSetupUsesAHeldCopyOnASharedDrive(t *testing.T) {
	plan := setup.CodingModelPlan()
	pin := plan.Assets[0].Download
	shared := t.TempDir()
	page := modelPage("sha256:"+pin.SHA256, pin.Bytes)
	file := filepath.Join(shared, filepath.FromSlash(page.Manifests[0].Manifest.Entries[0].Locator))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := trustedpath.CheckFile(file, trustedpath.MachineOwners()); err == nil {
		t.Skip("the trust check passes the test's file on this system")
	}
	found := &inventoryFake{found: page, listed: content.InventoryPage{Outcome: content.InventoryOutcomePage,
		Stores: []content.Store{{Name: "hub", Locator: shared}}}}
	lookup, err := stepFindPinned(t.Context(), plan, inventoryAt(found))
	if err != nil || lookup.Local == nil || *lookup.Local != (setup.StepLocal{Store: "hub", Object: "object-1"}) {
		t.Fatalf("the copy on a shared drive = %+v, %v; want it used in place", lookup, err)
	}
}
