package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// holdWithoutDeleteSharing opens path as a real-time scanner does: readers
// and writers may share it, a rename or delete may not.
func holdWithoutDeleteSharing(t *testing.T, path string) windows.Handle {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A result's partial file that another process holds open for a moment
// still becomes the sink once the hold ends, inside the command's wait. On
// 2026-11-23 a download's result rename failed at once under parallel test
// load: "being used by another process".
func TestFinishResultWaitsOutABriefHoldOnThePartial(t *testing.T) {
	dir := t.TempDir()
	partial, sink := filepath.Join(dir, "thing.bin.part"), filepath.Join(dir, "thing.bin")
	if err := os.WriteFile(partial, []byte("result bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := holdWithoutDeleteSharing(t, partial)
	if err := os.Rename(partial, sink); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		windows.CloseHandle(h)
		t.Fatalf("the hold does not refuse a rename: %v", err)
	}
	released := time.AfterFunc(300*time.Millisecond, func() { windows.CloseHandle(h) }) // product wait: the brief hold finishResult outlasts
	defer released.Stop()

	w := newWaiting(0)
	defer w.stop()
	if err := finishResult(w, "jobs result", partial, sink, nil); err != nil {
		t.Fatalf("the result was not placed after the hold ended: %v", err)
	}
	if got, err := os.ReadFile(sink); err != nil || string(got) != "result bytes" {
		t.Fatalf("sink after the hold: %q %v", got, err)
	}
	if _, err := os.Lstat(partial); !os.IsNotExist(err) {
		t.Fatalf("the partial remains: %v", err)
	}
}

// A hold that outlasts the command's own wait ends the command with the
// rename's error once the wait passes.
func TestFinishResultStopsAtTheCommandsWait(t *testing.T) {
	dir := t.TempDir()
	partial, sink := filepath.Join(dir, "thing.bin.part"), filepath.Join(dir, "thing.bin")
	if err := os.WriteFile(partial, []byte("result bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := holdWithoutDeleteSharing(t, partial)
	defer windows.CloseHandle(h)

	const budget = 400 * time.Millisecond
	// The wait's deadline is set inside newWaiting, so the measured span starts first.
	began := time.Now()
	w := newWaiting(budget)
	defer w.stop()
	err := finishResult(w, "jobs result", partial, sink, nil)
	if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("a held partial: %v, want the sharing violation", err)
	}
	if took := time.Since(began); took < budget {
		t.Fatalf("the rename gave up after %v, before the %v wait", took, budget)
	}
	if _, err := os.Lstat(sink); !os.IsNotExist(err) {
		t.Fatalf("a sink appeared: %v", err)
	}
}
