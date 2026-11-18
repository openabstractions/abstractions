//go:build oa_identitytest && windows

package main

import (
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// A catalog another program holds is not read: its digest is not known, the
// trust check reads it as "not known" and never as untrusted, and the next
// reading, with the file free, decides. A catalog that is gone lists nothing.
func TestHeldPackageCatalogIsNotKnown(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "release.sha256")
	if err := os.WriteFile(path, []byte("floor 0.9.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) ([]byte, error) { return oasetup.ReadPackageCatalog(t.Context(), path) }
	held := oasetup.ReadCatalogFolder(dir, []string{"release.sha256"}, read, t.Logf)
	_ = windows.CloseHandle(h)
	err = held.Vouch("0000000000000000000000000000000000000000000000000000000000000000")
	if !errors.Is(err, oasetup.ErrCatalogUnread) || readingOf(err) != trustNotKnown {
		t.Fatalf("a held catalog: %v", err)
	}
	gone := oasetup.ReadCatalogFolder(dir, []string{"gone.sha256"}, read, t.Logf)
	if err := gone.Vouch("00"); !errors.Is(err, oasetup.ErrNotListed) {
		t.Fatalf("a catalog that is gone: %v", err)
	}
	free := oasetup.ReadCatalogFolder(dir, []string{"release.sha256"}, read, t.Logf)
	if free.Unread != nil && !errors.Is(free.Unread, oasetup.ErrCatalogNotMachineOwned) {
		t.Fatalf("the free catalog was not read: %v", free.Unread)
	}
}

// While the catalog with the highest floor is not read, a digest an older
// catalog lists above its own lower floor is not known: the floor itself is
// not known.
func TestHeldHigherFloorCatalogVouchesNothing(t *testing.T) {
	dir := t.TempDir()
	digest := "1111111111111111111111111111111111111111111111111111111111111111"
	older := filepath.Join(dir, "older.sha256")
	newer := filepath.Join(dir, "newer.sha256")
	if err := os.WriteFile(older, []byte("floor 0.8.0\n"+digest+" app.exe 0.8.5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newer, []byte("floor 0.9.0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(newer)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	// The machine-owned check is the reader's; this test reads the bytes.
	read := func(path string) ([]byte, error) {
		data, err := oasetup.ReadPackageCatalog(t.Context(), path)
		if errors.Is(err, oasetup.ErrCatalogNotMachineOwned) {
			return os.ReadFile(path)
		}
		return data, err
	}
	catalogs := oasetup.ReadCatalogFolder(dir, []string{"newer.sha256", "older.sha256"}, read, t.Logf)
	if err := catalogs.Vouch(digest); !errors.Is(err, oasetup.ErrCatalogUnread) {
		t.Fatalf("a digest below the held catalog's floor: %v", err)
	}
}
