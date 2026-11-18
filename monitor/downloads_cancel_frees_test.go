package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"testing"

	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// jobRootBytes is the size of every file under the runtime's job root.
func jobRootBytes(t *testing.T, root string) int64 {
	t.Helper()
	var n int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err == nil {
			n += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// TestDownloadsCancelledDownloadFreesItsDiskOnDelete cancels a moving
// download on the Downloads page of an isolated runtime, then presses
// Delete: the page reports the freed bytes, the row shows none kept, and
// the partial file is gone from the job root.
func TestDownloadsCancelledDownloadFreesItsDiskOnDelete(t *testing.T) {
	own(t)
	root := unitsRuntimeWith(t, liveExecution())
	origin := throttledOrigin(t, 1<<20).URL
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	id := submitLive(t, ctx, origin, liveFile{label: "Picture model", size: 64 << 20, seed: 21}, "cancel-frees")
	h := (&servicePanel{}).handler("test-key")
	waitRow(t, h, id, "bytes on disk", func(r downloadRowView) bool { return r.BytesPerSecond > 0 })
	if got := press(t, h, id, "cancel"); got != "requested" {
		t.Fatalf("cancel: %s", got)
	}
	kept := waitRow(t, h, id, "cancelled with its partial kept", func(r downloadRowView) bool {
		return r.State == api.WorkStateCancelled && r.PartialBytes > 0
	})
	before := jobRootBytes(t, root)
	if before < kept.PartialBytes {
		t.Fatalf("the job root holds %d bytes, the row keeps %d", before, kept.PartialBytes)
	}

	r := downloadsRequest(t, h, "POST", "/downloads/rows", `{"operation":"`+id+`","action":"delete"}`)
	var answer struct {
		Outcome string
		Freed   int64
	}
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &answer) != nil || answer.Outcome != "deleted" || answer.Freed < kept.PartialBytes {
		t.Fatalf("delete: %d %s (kept %d)", r.Code, r.Body.String(), kept.PartialBytes)
	}
	waitRow(t, h, id, "no partial kept", func(r downloadRowView) bool { return r.PartialBytes == 0 })
	if after := jobRootBytes(t, root); before-after < kept.PartialBytes {
		t.Fatalf("the job root went from %d to %d bytes after freeing %d", before, after, kept.PartialBytes)
	}
}
