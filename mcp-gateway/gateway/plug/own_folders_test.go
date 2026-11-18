package plug

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInFoldersByIdentityAndByName(t *testing.T) {
	root := t.TempDir()
	own := filepath.Join(root, "oa")
	other := filepath.Join(root, "oa-other")
	for _, dir := range []string{own, other} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	present := filepath.Join(own, "plug.exe")
	if err := os.WriteFile(present, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(root, "removed", "plug.exe")
	cases := []struct {
		name    string
		program string
		folders []string
		want    bool
	}{
		{"file present", present, []string{own}, true},
		{"file not yet written", filepath.Join(own, "later.exe"), []string{own}, true},
		{"folder and file gone", gone, []string{filepath.Join(root, "removed")}, true},
		{"folder with the same beginning", filepath.Join(other, "plug.exe"), []string{own}, false},
		{"the folder itself", own, []string{own}, false},
		{"relative path", filepath.Join("oa", "plug.exe"), []string{own}, false},
	}
	for _, c := range cases {
		if got := InFolders(c.program, c.folders); got != c.want {
			t.Errorf("%s: InFolders(%q, %q) = %v, want %v", c.name, c.program, c.folders, got, c.want)
		}
	}
}

func TestSameProgramByIdentityAndByName(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "plug.exe")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if !SameProgram(file, filepath.Join(dir, ".", "plug.exe")) {
		t.Error("an existing program was not the same as its own uncleaned spelling")
	}
	if SameProgram(file, filepath.Join(dir, "other.exe")) {
		t.Error("two programs were one")
	}
	gone := filepath.Join(dir, "gone", "plug.exe")
	if !SameProgram(gone, gone) {
		t.Error("a program whose file is gone was not recognised by its name")
	}
	if SameProgram("plug.exe", "plug.exe") {
		t.Error("a relative command matched")
	}
}
