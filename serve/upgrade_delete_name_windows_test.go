package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A removed earlier program leaves its folder empty at once, although another
// program, such as a virus scanner, still holds the file open.
func TestUpgradeDeleteLeavesNoNameWhileAnotherHandleIsOpen(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "aside")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "openabstractionsw.exe")
	if err := os.WriteFile(path, []byte("earlier program"), 0o644); err != nil {
		t.Fatal(err)
	}
	wide, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE)
	other, err := windows.CreateFile(wide, windows.GENERIC_READ, share, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(other)
	h, err := windows.CreateFile(wide, windows.GENERIC_READ|windows.DELETE, share, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(h), path)
	if err := oasetup.DeleteUpgradeFile(file); err != nil {
		_ = file.Close()
		t.Fatalf("delete: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(folder); err != nil {
		t.Fatalf("the folder kept the removed program's name while another handle was open: %v", err)
	}
}
