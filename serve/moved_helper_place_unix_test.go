//go:build darwin || linux

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// The placed file's hash is made once per file key and change time; a write
// to the file makes it again.
func TestPlacedFileHashKeptPerKeyAndChangeTime(t *testing.T) {
	ctx := context.Background()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "oa-helper")
	if err := os.WriteFile(program, []byte("first image"), 0o700); err != nil {
		t.Fatal(err)
	}
	d := &applicationDirectory{}
	first, changed, err := d.movedHelperPlace(ctx, program, nil)
	if err != nil || first.Hash == "" {
		t.Fatalf("first read: %+v %v", first, err)
	}
	proof := movedPlaceProof{key: first.Key, changed: changed.UnixNano(), bytes: first.Bytes}
	d.keepMovedPlaceHash(proof, "kept")
	again, _, err := d.movedHelperPlace(ctx, program, nil)
	if err != nil || again.Hash != "kept" {
		t.Fatalf("an unchanged file was hashed again: %q %v", again.Hash, err)
	}
	if err := os.WriteFile(program, []byte("other image"), 0o700); err != nil {
		t.Fatal(err)
	}
	written, _, err := d.movedHelperPlace(ctx, program, nil)
	if err != nil || written.Hash == "kept" || written.Hash == first.Hash {
		t.Fatalf("a written file kept its old hash: %q %v", written.Hash, err)
	}
}
