package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	inference "github.com/openabstractions/abstraction-inference/go"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	storage "github.com/openabstractions/abstraction-storage/go"
)

// STO-T9 on the runtime's own store: the scheduled scrub moves a corrupted
// blob to quarantine with one STO-T6 record, leaves the good blobs as they
// were, and saves its cursor.
func TestRuntimeContentScrubQuarantinesCorruptBlob(t *testing.T) {
	state := t.TempDir()
	content, err := composeContent(runtimeFlags{endpoint: "content-scrub-test"}, state, testRights(t, state))
	if err != nil {
		t.Fatal(err)
	}
	log := &outputLog{}
	content.sink = log
	var reported []error
	content.report = func(err error) { reported = append(reported, err) }
	good := map[string][]byte{}
	for _, body := range [][]byte{[]byte("good picture"), []byte("good speech")} {
		digest := digestOf(body)
		if outcome := content.commitBytes(digest, body); outcome != inference.ContentResolved {
			t.Fatalf("commit=%v", outcome)
		}
		good[digest] = body
	}
	original := []byte("stored picture")
	bad := digestOf(original)
	if outcome := content.commitBytes(bad, original); outcome != inference.ContentResolved {
		t.Fatalf("commit=%v", outcome)
	}
	found, _ := content.store.Find(bad)
	path := content.store.Path(found)
	rotten := []byte("rotten picture")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, rotten, 0o600); err != nil {
		t.Fatal(err)
	}

	first, interval := contentScrubFirstPass, contentScrubInterval
	contentScrubFirstPass, contentScrubInterval = time.Millisecond, time.Hour
	t.Cleanup(func() { contentScrubFirstPass, contentScrubInterval = first, interval })
	ctx, cancel := context.WithCancel(context.Background())
	wait := content.serveContentScrub(ctx)
	deadline := time.Now().Add(30 * time.Second)
	for len(log.find("abstraction.storage/scrub.pass")) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wait()
	if len(reported) != 0 {
		t.Fatalf("reported %v", reported)
	}

	removed := log.find("abstraction.storage/retention.removed")
	if len(removed) != 1 {
		t.Fatalf("STO-T6 records %+v", removed)
	}
	record := removed[0]
	if record.Level != logstore.LevelWarn || record.Attrs["class"] != "cache" || record.Attrs["key"] != bad || record.Attrs["kind"] != "scrub" ||
		record.Attrs["level"] != "default" || record.Attrs["actual"] != digestOf(rotten) {
		t.Fatalf("STO-T6 record %+v", record)
	}
	if _, ok := content.store.Find(bad); ok {
		t.Fatal("the corrupt blob is still served under its digest")
	}
	kept, err := os.ReadFile(filepath.Join(content.store.Root(), filepath.FromSlash(record.Attrs["name"])))
	if err != nil || !bytes.Equal(kept, rotten) {
		t.Fatalf("quarantined bytes %q %v", kept, err)
	}
	for digest, body := range good {
		data, outcome := readStored(t, content.store, digest)
		if !outcome || !bytes.Equal(data, body) {
			t.Fatalf("good blob %s: %q", digest, data)
		}
	}
	pass := log.find("abstraction.storage/scrub.pass")
	if len(pass) != 1 || pass[0].Attrs["checked"] != "3" || pass[0].Attrs["quarantined"] != "1" || pass[0].Attrs["complete"] != "true" {
		t.Fatalf("pass lines %+v", pass)
	}
	if raw, err := os.ReadFile(content.scrubCursorPath()); err == nil && !bytes.Contains(raw, []byte(`"after":""`)) {
		t.Fatalf("cursor after a complete walk: %s", raw)
	}
}

func readStored(t *testing.T, store *storage.ContentStore, digest string) ([]byte, bool) {
	t.Helper()
	ref, ok := store.Find(digest)
	if !ok {
		return nil, false
	}
	data, err := os.ReadFile(store.Path(ref))
	return data, err == nil
}
