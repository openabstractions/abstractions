//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// A removal stops on an entry it cannot read in a root-only folder, and
// passes the same entry once every account can change the folder.
func TestAdminConnectRemovalStopsOnAnUnreadEntryOnlyInAnAdministratorFolder(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("the folder must be root's and the entry a bind mount: run as root")
	}
	folder, err := os.MkdirTemp("/var/lib", "oa-admin-connect-unread")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(folder) })
	if err := os.Chmod(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(folder, "unread.json")
	if err := os.WriteFile(entry, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Reading this process's memory at offset zero fails with EIO.
	if err := unix.Mount("/proc/self/mem", entry, "", unix.MS_BIND, ""); err != nil {
		t.Skipf("bind mount: %v", err)
	}
	t.Cleanup(func() { _ = unix.Unmount(entry, unix.MNT_DETACH) })
	d := &applicationDirectory{dir: t.TempDir()}
	if _, err := d.readAdminConnect(folder, false); err == nil {
		t.Fatal("an unread entry in a root-only folder let the removal go ahead")
	}
	if err := os.Chmod(folder, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := d.readAdminConnect(folder, false); err != nil {
		t.Fatalf("an unread entry in a folder every account can change stopped the removal: %v", err)
	}
}
