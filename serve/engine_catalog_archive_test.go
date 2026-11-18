package main

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A fetched archive that cannot be deleted after a good install leaves the
// install standing and writes one log line naming it.
func TestDropFetchedArchiveLogsAFailedDelete(t *testing.T) {
	savedOutput, savedFlags := log.Writer(), log.Flags()
	t.Cleanup(func() {
		log.SetOutput(savedOutput)
		log.SetFlags(savedFlags)
	})
	var out strings.Builder
	log.SetOutput(&out)

	// A folder with a file in it refuses os.Remove on every platform.
	archive := filepath.Join(t.TempDir(), "build.zip")
	if err := os.MkdirAll(filepath.Join(archive, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	dropFetchedArchive(archive)
	if !strings.Contains(out.String(), "kept its fetched archive "+archive) {
		t.Fatalf("no log line for the kept archive: %q", out.String())
	}

	out.Reset()
	gone := filepath.Join(t.TempDir(), "gone.zip")
	if err := os.WriteFile(gone, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	dropFetchedArchive(gone)
	if _, err := os.Stat(gone); !os.IsNotExist(err) || out.Len() != 0 {
		t.Fatalf("a deletable archive stayed or logged: %v %q", err, out.String())
	}
}
