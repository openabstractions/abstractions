package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The stored holder of an integration's name is read as one regular file.
// A pipe or a link at its path answers at once with an error, so a
// registration that compares with it never waits on it. A linked folder
// earlier on the path is followed.
func TestNameHolderPathIsOneRegularFile(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "acme-notes")
	if err := os.WriteFile(image, []byte("acme-notes"), 0o755); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(image, link); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	for _, path := range []string{pipe, link} {
		answered := make(chan error, 1)
		go func() {
			_, _, err := verifyNameImage(ctx, path)
			answered <- err
		}()
		select {
		case err := <-answered:
			if err == nil {
				t.Errorf("%s was read as the holder's image", filepath.Base(path))
			}
		case <-ctx.Done():
			t.Fatalf("reading the holder at %s waited until the test's deadline", filepath.Base(path))
		}
	}
	if _, _, err := verifyNameImage(ctx, image); err != nil {
		t.Errorf("the holder's regular file was not read: %v", err)
	}
	// A linked folder on the path, as a merged /bin or an ostree /home is,
	// still reaches the holder's file.
	linked := filepath.Join(dir, "linked")
	if err := os.Symlink(dir, linked); err != nil {
		t.Fatal(err)
	}
	if _, _, err := verifyNameImage(ctx, filepath.Join(linked, "acme-notes")); err != nil {
		t.Errorf("the holder's file under a linked folder was not read: %v", err)
	}
}

// A link put at the holder's path after its check is refused: the path's
// own entry is compared with the held file, and the link's target is not
// read as the holder.
func TestNameHolderLinkAfterCheckIsRefused(t *testing.T) {
	dir := t.TempDir()
	image := filepath.Join(dir, "acme-notes")
	other := filepath.Join(dir, "other")
	for _, p := range []string{image, other} {
		if err := os.WriteFile(p, []byte(filepath.Base(p)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	probe := filepath.Join(dir, "probe")
	if err := os.Symlink(other, probe); err != nil {
		t.Skipf("this account makes no symbolic link: %v", err)
	}
	nameImageChecked = func(program string) {
		if err := os.Remove(program); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(other, program); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { nameImageChecked = nil })
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	if _, _, err := verifyNameImage(ctx, image); err == nil {
		t.Error("the target of a link put at the holder's path after its check was read as the holder")
	}
}
