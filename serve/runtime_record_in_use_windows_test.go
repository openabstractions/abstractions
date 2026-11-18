//go:build windows

package main

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	logstore "github.com/openabstractions/abstraction-logging/go/service/store"

	"golang.org/x/sys/windows"
)

// A real start whose message store holds a settled tombstone with its id file
// open in another process's way: the start goes on, the pass leaves the id
// file and its tombstone for the next pass with one log line, and the pass
// after the file is free removes both.
func TestRuntimeStartLeavesAHeldMessageRecordForTheNextPass(t *testing.T) {
	options, _ := isolatedRuntime(t)
	store, err := openMessageStore(options.stateDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	seed := retentionSeed{dir: store.dir, t: t}
	old := time.Now().Add(-30 * 24 * time.Hour)
	record := seed.write("keys/"+retentionKey('1')+".json", retentionTombstone(retentionKey('1'), retentionToken('a'), "app-1-x", old, true))
	id := seed.write("ids/"+messageDigest("app-1-x")+".json", messageIDPointer{Profile: "messages-id@1", ID: "app-1-x", Key: retentionKey('1'), Token: retentionToken('a'), ExpiresUnixMs: old.UnixMilli()})
	// A reader that shares reading only, as a scanner may: a delete fails
	// with a sharing violation while it is open.
	name, err := windows.UTF16PtrFromString(id)
	if err != nil {
		t.Fatal(err)
	}
	held, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	closeHeld := func() {
		if !closed {
			closed = true
			windows.CloseHandle(held)
		}
	}
	t.Cleanup(closeHeld)

	savedFirst, savedInterval := runtimeRecordFirstPass, runtimeRecordInterval
	runtimeRecordFirstPass, runtimeRecordInterval = 0, 3*time.Second
	t.Cleanup(func() { runtimeRecordFirstPass, runtimeRecordInterval = savedFirst, savedInterval })

	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	})
	original := runtimeDiag.Load()
	if original == nil {
		t.Fatal("the runtime has no diagnostic sink")
	}
	var mu sync.Mutex
	var lines []string
	counting := &runtimeDiagnostics{emitter: original.emitter, admit: func(record logstore.Record, emitter logstore.Emitter) error {
		if strings.Contains(record.Msg, "is in use") {
			mu.Lock()
			lines = append(lines, record.Msg)
			mu.Unlock()
		}
		return original.admit(record, emitter)
	}}
	if !runtimeDiag.CompareAndSwap(original, counting) {
		t.Fatal("the runtime's diagnostic sink changed")
	}
	t.Cleanup(func() { runtimeDiag.CompareAndSwap(counting, original) })
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(lines)
	}
	eventuallyInTest(t, "the in-use line", func() bool { return len(seen()) > 0 })
	if !retentionPresent(t, id) || !retentionPresent(t, record) {
		t.Fatal("the pass removed a record whose id file is held")
	}
	if got := seen()[0]; got != "retention: "+filepath.Join("ids", filepath.Base(id))+" is in use; the next pass removes it" {
		t.Fatalf("the pass logged %q", got)
	}
	closeHeld()
	eventuallyInTest(t, "the next pass removing the freed record", func() bool { return !retentionPresent(t, record) && !retentionPresent(t, id) })
}
