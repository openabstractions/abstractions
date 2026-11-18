package product

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// privateInput guards a cross-repository fixture, using the body pinned by
// scripts/oa.py. The private gate runs this check; a published checkout skips
// only when its separately published input is absent.
func privateInput(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(parts...)
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		dir, _ := filepath.Abs(".")
		for {
			if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
				if _, err := os.Stat(filepath.Join(dir, "scripts", "split.manifest")); err == nil {
					t.Fatalf("%s is missing from the private workspace; fix the path this test names", filepath.ToSlash(path))
				}
				break
			}
			if filepath.Dir(dir) == dir {
				break
			}
			dir = filepath.Dir(dir)
		}
		t.Skipf("%s is private-workspace input this repository does not publish; the private gate runs this check", filepath.ToSlash(path))
	}
	return path
}
