package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	config "github.com/openabstractions/abstraction-config/go"
	archive "github.com/openabstractions/abstraction-download/go/archive"
)

// Engine check's own runtime reads none of the account's settings. With the
// account's download archive set, an ordinary isolated runtime inherits that
// folder (DL-R61, ruling 4) and engine check's runtime keeps no archive at
// all, so its inventory never lists or hashes the person's archive.
func TestEngineCheckRuntimeReadsNoAccountArchive(t *testing.T) {
	user := config.UserPath()
	if user == "" {
		t.Skip("no per-user configuration folder on this platform")
	}
	saved, err := os.ReadFile(user)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if saved == nil {
			os.Remove(user)
			return
		}
		if err := os.WriteFile(user, saved, 0o600); err != nil {
			t.Error(err)
		}
	})
	if err := os.MkdirAll(filepath.Dir(user), 0o700); err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	setUserSetting(t, user, archiveFolderKey, folder)

	for _, c := range []struct {
		name        string
		engineCheck bool
		want        string
	}{
		{"isolated runtime inherits the account archive", false, filepath.Clean(folder)},
		{"engine check runtime keeps none", true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			options, _ := isolatedRuntime(t)
			options.engineCheck = c.engineCheck
			stop := startInferenceRuntime(t, options)
			got := archive.Folder()
			stop()
			if got != c.want {
				t.Fatalf("download archive folder %q, want %q", got, c.want)
			}
		})
	}
}
