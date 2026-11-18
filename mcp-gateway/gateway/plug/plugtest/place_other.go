//go:build !linux

package plugtest

import (
	"os"
	"path/filepath"
	"testing"
)

// PlaceTree answers where a fixture tree lies: on this system where it is.
// A file source answers its folder.
func PlaceTree(t testing.TB, source string) string {
	t.Helper()
	info, err := os.Stat(source)
	if err != nil {
		t.Fatal(err)
	}
	if info.IsDir() {
		return source
	}
	return filepath.Dir(source)
}

// PlaceInto places the files of source into placed, a folder PlaceTree
// answered, and answers placed.
func PlaceInto(t testing.TB, placed, source string) string {
	t.Helper()
	if err := os.CopyFS(placed, os.DirFS(source)); err != nil {
		t.Fatal(err)
	}
	return placed
}

// WriteFile writes data as the placed file path, replacing a file already
// there.
func WriteFile(t testing.TB, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

// Remove removes a placed file or folder.
func Remove(t testing.TB, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}
