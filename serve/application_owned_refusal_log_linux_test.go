//go:build linux

package main

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLinuxRefusedHelperStartIsKeptInTheRuntimeLog: a refused helper start
// is a record of the runtime's log store at its default keep level, and it is
// on disk once the store closes.
func TestLinuxRefusedHelperStartIsKeptInTheRuntimeLog(t *testing.T) {
	kept := runtimeLogFiles(t, func() {
		logOwnedRefusal("oa-test-app", "/nowhere/helper", 0, errors.New("the held file changed"))
	})
	if !strings.Contains(kept, "application host: refused oa-test-app helper /nowhere/helper") {
		t.Fatalf("the refusal is not in the runtime's log files:\n%.4000s", kept)
	}
}

// runtimeLogFiles is the text of the runtime log store's files once fn has
// run with the store open and the store has closed.
func runtimeLogFiles(t *testing.T, fn func()) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "logging")
	sink, closer, err := runtimeLogSink(filepath.Join(dir, "records.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	stop, err := useRuntimeDiagnostics(sink)
	if err != nil {
		t.Fatal(err)
	}
	fn()
	stop()
	if err := closer.Close(); err != nil {
		t.Fatal(err)
	}
	var kept bytes.Buffer
	_ = filepath.WalkDir(dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			return nil
		}
		if strings.HasSuffix(name, ".gz") {
			if z, err := gzip.NewReader(bytes.NewReader(raw)); err == nil {
				raw, _ = io.ReadAll(z)
			}
		}
		kept.Write(raw)
		return nil
	})
	return kept.String()
}
