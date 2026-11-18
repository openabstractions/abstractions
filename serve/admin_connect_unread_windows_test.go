//go:build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A malformed entry never stops a removal, and an entry it cannot read in a
// folder the account can change never stops it either.
func TestAdminConnectRemovalPassesAnUnreadEntryInAnOpenFolder(t *testing.T) {
	folder := t.TempDir()
	d := &applicationDirectory{dir: t.TempDir()}
	if err := os.WriteFile(filepath.Join(folder, "malformed.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := d.readAdminConnect(folder, false); err != nil {
		t.Fatalf("a malformed entry stopped the read: %v", err)
	}
	locked := filepath.Join(folder, "locked.json")
	if err := os.WriteFile(locked, []byte(`{"format":1,"program":"C:\\app.exe"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(locked)
	if err != nil {
		t.Fatal(err)
	}
	// No sharing: every other open of the entry fails while this is held.
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(h)
	if _, err := d.readAdminConnect(folder, false); err != nil {
		t.Fatalf("an unread entry in a folder the account can change stopped the removal: %v", err)
	}
}
