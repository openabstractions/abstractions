package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"testing"
)

// inertNativeImage holds a file written at program, as a Linux start does.
func inertNativeImage(t *testing.T, program string) oasetup.OwnedApplicationNativeImage {
	t.Helper()
	if err := os.WriteFile(program, []byte("inert"), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(program)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	return oasetup.OwnedApplicationNativeImage{File: file}
}
