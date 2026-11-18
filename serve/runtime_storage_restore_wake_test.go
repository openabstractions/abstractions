package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	storage "github.com/openabstractions/abstraction-storage/go"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// WORK-FOLLOWED-BY-PUSH: the restore worker reads its store when it starts
// and again on each submission's in-process wake, and a store it cannot read
// is reported on every pass. With an unreadable record the store never
// reports a change, so every pass after the first is a wake's.
func TestArchiveRestoreWorkerPassesOnWakeAndReportsListErrors(t *testing.T) {
	folder := t.TempDir()
	store, err := storage.NewContentStore(runtimeContentStore, filepath.Join(folder, "store"))
	if err != nil {
		t.Fatal(err)
	}
	reports := make(chan error, 8)
	content := &runtimeContent{store: store, report: func(err error) { reports <- err }}
	jobs, err := content.archiveRestoreJobs()
	if err != nil {
		t.Fatal(err)
	}
	// A record file that cannot be decoded makes every List answer an error.
	if err := os.WriteFile(filepath.Join(store.Root(), "archive-restore-jobs", "jobs", "unreadable.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.List(); err == nil {
		t.Fatal("fixture: List read the unreadable record")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		place := func(context.Context, storageservice.ArchiveActor, string, string, int64, io.Reader, func(context.Context, storageservice.WriteCall) error) error {
			t.Error("placed with no restore job")
			return nil
		}
		release := func(storageservice.ArchiveActor, string, string, int64) error { return nil }
		content.archiveRestoreWorker(ctx, &runtimeAsks{}, place, release)
	}()
	defer func() { cancel(); <-done }()
	pass := func(which string) {
		t.Helper()
		select {
		case err := <-reports:
			if err == nil {
				t.Fatalf("%s: reported a nil error", which)
			}
		case <-ctx.Done():
			t.Fatalf("%s: no pass reported the unreadable store", which)
		}
	}
	pass("start")
	for range 3 {
		content.wakeArchiveRestore()
		pass("wake")
	}
}
