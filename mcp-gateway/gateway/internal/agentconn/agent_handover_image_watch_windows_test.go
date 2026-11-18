package agentconn

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestAgentPublishedImageWatchSeesReplacement(t *testing.T) {
	folder := t.TempDir()
	program := filepath.Join(folder, "oa-codex-integration.exe")
	oldImage := filepath.Join(folder, "oa-codex-integration.exe.0123456789abcdef.tmp.previous")
	newImage := filepath.Join(folder, "staged.exe")
	for _, path := range []string{program, newImage} {
		if err := os.WriteFile(path, []byte("fixture connector"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	changes, stop, err := newAgentPublishedImageWatch(program)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	ctx, cancel := context.WithTimeout(t.Context(), testBound(t))
	defer cancel()
	readKey := func(path string) string {
		t.Helper()
		key, err := agentPublishedImageKey(ctx, path)
		if err != nil || key == "" {
			t.Fatalf("file key for %s: %q, %v", filepath.Base(path), key, err)
		}
		return key
	}
	before, staged := readKey(program), readKey(newImage)
	if before == staged {
		t.Fatal("fixture files have the same occurrence")
	}
	if err := os.Rename(program, oldImage); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(newImage, program); err != nil {
		t.Fatal(err)
	}
	select {
	case _, open := <-changes:
		if !open {
			t.Fatal("published-image watch ended before the replacement")
		}
	case <-ctx.Done():
		t.Fatal("published-image replacement did not signal")
	}
	if after := readKey(program); after != staged {
		t.Fatalf("the published file is %q, want the staged occurrence %q", after, staged)
	}
	if moved := readKey(oldImage); moved != before {
		t.Fatalf("the moved file is %q, want the original occurrence %q", moved, before)
	}
}
