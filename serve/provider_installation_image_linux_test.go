package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"
)

const machineCacheFolder = "/var/cache"

// registrableMachineFolder is installedPerMachine in a folder a Linux
// registration image may lie in: it and every folder above it are root's
// alone (openHeldApplicationImage). The system temporary folder is writable
// by others, and there a shipped engine's declaration never registers (the
// hosted Ubuntu runner, RC 20261222). An account other than root has no such
// folder to place a fixture in.
func registrableMachineFolder(t *testing.T) string {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root: a Linux registration image must lie in root's folders alone")
	}
	// A test's own temporary and home folders lie below /tmp or /var/tmp;
	// /var/cache is root's alone on the root file system.
	if err := trustedpath.CheckFolderWithin(machineCacheFolder, trustedpath.MachineOwners()); err != nil {
		t.Skipf("needs a folder that is root's alone: %v", err)
	}
	machine, err := os.MkdirTemp(machineCacheFolder, "oa-registrable-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(machine); err != nil {
			t.Error(err)
		}
	})
	savedMachine, savedUser := standingInstallFolders, standingUserInstallFolder
	t.Cleanup(func() { standingInstallFolders, standingUserInstallFolder = savedMachine, savedUser })
	standingInstallFolders = func() []string { return []string{filepath.Clean(machine)} }
	standingUserInstallFolder = func() string { return "" }
	return machine
}
