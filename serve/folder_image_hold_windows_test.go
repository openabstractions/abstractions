//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The image a carry checks is held with writers excluded until the pin is
// written: no writer opens it in between.
func TestHeldFolderImageExcludesWriters(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.exe")
	writeUnsignedImage(t, path, "App", true)
	held, ok, err := holdFolderImage(t.Context(), path)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	defer held.Close()
	if w, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		w.Close()
		t.Fatal("a writer opened the held image between its check and its pin")
	}
}
