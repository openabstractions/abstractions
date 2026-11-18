//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestBoxSearchPathPutsInstallFolderFirst: a box's PATH starts with the
// program's install folder and keeps the account's PATH whole after it.
func TestBoxSearchPathPutsInstallFolderFirst(t *testing.T) {
	user := strings.Join([]string{filepath.Join(t.TempDir(), "tools"), "relative"}, string(filepath.ListSeparator))
	install := filepath.Join(os.Getenv("ProgramFiles"), "App")
	env := boxSearchPath([]string{"Path=" + user, "TEMP=x"}, []string{install})
	want := "Path=" + install + string(filepath.ListSeparator) + user
	if len(env) != 2 || env[0] != want || env[1] != "TEMP=x" {
		t.Fatalf("the box environment %q, want %q first", env, want)
	}
}
