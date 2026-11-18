package setup

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	cas "github.com/openabstractions/abstraction-cas/go"
)

func TestPictureConfigWriteRepairsOversizedOldContent(t *testing.T) {
	home := Home{Config: t.TempDir()}
	path := pictureStoreConfig(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte(" "), 1<<20+1), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []byte("{\"extra_roots\":[]}\n")
	if err := writePictureStoreConfig(t.Context(), path, want); err != nil {
		t.Fatalf("repairing oversized old configuration: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("repaired configuration got %q, error %v", got, err)
	}
}

func TestPictureConfigWriteKeepsTargetAndLockLinkContents(t *testing.T) {
	home := Home{Config: t.TempDir()}
	path := pictureStoreConfig(home)
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	target, lock := filepath.Join(dir, "target.json"), filepath.Join(dir, "lock")
	prior, lockBytes := []byte("old catalogue"), []byte("lock contents")
	if err := os.WriteFile(target, prior, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, lockBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, link := range []struct{ destination, name string }{{target, path}, {lock, path + ".lock"}} {
		if err := os.Symlink(link.destination, link.name); err != nil {
			if runtime.GOOS == "windows" {
				t.Skip("Windows file links are unavailable in this test account")
			}
			t.Fatal(err)
		}
	}

	want := []byte("new catalogue")
	if err := writePictureStoreConfig(t.Context(), path, want); err != nil {
		t.Fatal(err)
	}
	for path, value := range map[string][]byte{path: want, target: prior, lock: lockBytes} {
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, value) {
			t.Fatalf("%s got %q, error %v", filepath.Base(path), got, err)
		}
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("configuration link was not replaced: %v, %v", info, err)
	}
	if info, err := os.Lstat(path + ".lock"); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("lock link changed: %v, %v", info, err)
	}
}

func TestPictureConfigWriteBoundsTheNewValueAndHonorsCancellation(t *testing.T) {
	home := Home{Config: filepath.Join(t.TempDir(), "not-created")}
	path := pictureStoreConfig(home)
	if err := writePictureStoreConfig(t.Context(), path, make([]byte, 1<<20+1)); !errors.Is(err, cas.ErrTooLarge) {
		t.Fatalf("oversized new configuration: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := writePictureStoreConfig(ctx, pictureStoreConfig(home), []byte("new catalogue")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled configuration write: %v", err)
	}
	if _, err := os.Lstat(home.Config); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a rejected write opened the Setup folder: %v", err)
	}
}

func TestPictureConfigConcurrentWritesCommitWholeValuesAndKeepIdenticalValue(t *testing.T) {
	home := Home{Config: t.TempDir()}
	path := pictureStoreConfig(home)
	first, second := bytes.Repeat([]byte("a"), 4096), bytes.Repeat([]byte("b"), 8192)
	result := make(chan error, 2)
	register := func(data []byte) { result <- writePictureStoreConfig(t.Context(), path, data) }
	go register(first)
	go register(second)
	for range 2 {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	value, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(value, first) && !bytes.Equal(value, second) {
		t.Fatalf("concurrent writes produced a partial value: length %d, error %v", len(value), err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writePictureStoreConfig(t.Context(), path, value); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("identical content was replaced: %v", err)
	}
}
