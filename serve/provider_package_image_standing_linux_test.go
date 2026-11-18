//go:build linux

package main

import (
	"bytes"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// imageIsOurs makes the observed image's own standing (registryImageOurs)
// answer ours for every image, as Linux does for a program the release
// certificate or a listed developer certificate signed.
func imageIsOurs(t *testing.T, ours bool) {
	t.Helper()
	saved := registryImageOurs
	t.Cleanup(func() { registryImageOurs = saved })
	registryImageOurs = func(*oasetup.HeldApplicationManifest) bool { return ours }
}

// TestARegistryImageVerdictIsTheHeldFiles swaps the program's path for
// another file after the observation holds it: the verdict is asked of the
// held file, which still reads the first image, and the unsigned image held
// is not ours.
func TestARegistryImageVerdictIsTheHeldFiles(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "provider")
	first, second := []byte("#!/bin/sh\necho first\n"), []byte("#!/bin/sh\necho second\n")
	if err := os.WriteFile(program, first, 0o700); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, second, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := registryImageOurs
	t.Cleanup(func() { registryImageOurs = saved })
	var read []byte
	registryImageOurs = func(held *oasetup.HeldApplicationManifest) bool {
		if err := os.Rename(other, program); err != nil {
			t.Fatal(err)
		}
		if _, err := held.File.Seek(0, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		read, _ = io.ReadAll(held.File)
		return saved(held)
	}
	key, _, _, ours, err := observeRegistryImageStanding(t.Context(), program)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(read, first) {
		t.Fatalf("the verdict read %q, the held image is %q", read, first)
	}
	if ours || key == "" {
		t.Fatalf("an unsigned held image: ours %v, key %q", ours, key)
	}
}
