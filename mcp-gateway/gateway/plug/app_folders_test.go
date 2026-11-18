package plug

import (
	"path/filepath"
	"runtime"
	"testing"
)

// TestPersonFoldersFollowEnvironment reads the home and local data folders
// from the variables an agent app reads them from.
func TestPersonFoldersFollowEnvironment(t *testing.T) {
	home := filepath.Join(t.TempDir(), "person")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	local := filepath.Join(home, "local")
	t.Setenv("LOCALAPPDATA", local)
	config := filepath.Join(home, "config")
	t.Setenv("XDG_CONFIG_HOME", config)
	f := ReadPersonFolders()
	if f.Home != home || f.LocalData != local {
		t.Fatalf("person folders %+v, want home %s and local data %s", f, home, local)
	}
	if runtime.GOOS == "linux" && f.Config != config {
		t.Fatalf("config folder %q", f.Config)
	}
}
