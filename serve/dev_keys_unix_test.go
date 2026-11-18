//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The list folder repair refuses a link at the folder's name and leaves
// the folder it points to as it was.
func TestFolderRepairRefusesALink(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "elsewhere")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "dev-trust")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(link) })
	if err := giveFolderToRoot(link); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a linked list folder: %v", err)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the link's target changed: %v %v", info.Mode(), err)
	}
}

// The handover removal acts in the folder the entry was read from: when
// that folder's name moves to another folder while the entry is used, the
// file that was read leaves and the file now at the same path stays.
func TestHandoverRemovalStaysInTheFolderItRead(t *testing.T) {
	base := t.TempDir()
	folder := filepath.Join(base, "handover")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "entry.json")
	if err := os.WriteFile(path, []byte("entry"), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "moved")
	err := consumeDevHandover(path, func(raw []byte) error {
		if err := os.Rename(folder, moved); err != nil {
			return err
		}
		if err := os.Mkdir(folder, 0o700); err != nil {
			return err
		}
		return os.WriteFile(path, []byte("victim"), 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(moved, "entry.json")); !os.IsNotExist(err) {
		t.Fatalf("the file that was read stays: %v", err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "victim" {
		t.Fatalf("the file now at the path: %q %v", data, err)
	}
}
