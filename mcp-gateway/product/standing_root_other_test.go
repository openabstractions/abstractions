//go:build !windows

package product

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// On Linux and macOS the running program's folder vouches for its programs
// by path only when programfiles.RootOnly holds for it.
func TestInstallFoldersTrustARootOnlyInstallationRoot(t *testing.T) {
	const root = "/usr/bin"
	if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
		t.Skip("this system has no root-only " + root)
	}
	saved := executable
	t.Cleanup(func() { executable = saved })
	from := func(program string) []string {
		executable = func() (string, error) { return program, nil }
		return InstallFolders()
	}
	folders := from(filepath.Join(root, "openabstractions"))
	if !slices.Equal(folders, []string{root}) {
		t.Fatalf("a root-only installation root has no standing: %v", folders)
	}
	if !Shipped(filepath.Join(root, "modelhostd"), folders, nil, nil) {
		t.Fatal("a program in the root-only installation root has no standing")
	}
	if got := from("/tmp/openabstractions"); got != nil {
		t.Fatalf("a folder every user writes has standing: %v", got)
	}
}
