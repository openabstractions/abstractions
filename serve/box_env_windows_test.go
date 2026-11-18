//go:build windows

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// boxFoldersChild names the environment variable that makes this test binary
// answer as the forged-environment child of
// TestBoxFoldersIgnoreForgedEnvironment.
const boxFoldersChild = "OA_TEST_BOX_FOLDERS_CHILD"

type boxFoldersAnswer struct {
	Root      string
	Protected []string
}

// TestBoxFoldersIgnoreForgedEnvironment: the program that starts
// 'openabstractions run', 'box grant' or 'box remove' chooses their
// environment, and so does the program that starts the runtime. The box
// root with no --state-dir and the protected OA data folder come from the
// account's recorded profile.
// This test runs the lookups in a fresh process whose USERPROFILE, HOME,
// LOCALAPPDATA, APPDATA and ProgramFiles name a forged folder laid out as a
// profile: the box root must stay under the recorded profile, and the
// recorded OA data folder must stay protected. Nothing is created or read in
// the account's folders.
func TestBoxFoldersIgnoreForgedEnvironment(t *testing.T) {
	if os.Getenv(boxFoldersChild) != "" {
		t.Skip("the forged-environment child answers in TestBoxFoldersChild")
	}
	profile, err := windows.KnownFolderPath(windows.FOLDERID_Profile, windows.KF_FLAG_DEFAULT)
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(profile, "AppData", "Local")
	forged := t.TempDir()
	for _, sub := range []string{filepath.Join("AppData", "Local"), filepath.Join("AppData", "Roaming")} {
		if err := os.MkdirAll(filepath.Join(forged, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestBoxFoldersChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), boxFoldersChild+"=1",
		"USERPROFILE="+forged, "HOME="+forged, "ProgramFiles="+forged, "ProgramW6432="+forged,
		"LOCALAPPDATA="+filepath.Join(forged, "AppData", "Local"), "APPDATA="+filepath.Join(forged, "AppData", "Roaming"))
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("forged-environment child: %v\n%s", err, out)
	}
	line := out
	if i := strings.Index(string(out), "{"); i >= 0 {
		line = out[i:]
		if j := strings.Index(string(line), "\n"); j >= 0 {
			line = line[:j]
		}
	}
	var answer boxFoldersAnswer
	if err := json.Unmarshal(line, &answer); err != nil {
		t.Fatalf("forged-environment child answered %q: %v", out, err)
	}
	same := func(a, b string) bool { return strings.EqualFold(filepath.Clean(a), filepath.Clean(b)) }
	if want := filepath.Join(local, "OpenAbstractions", "runtime-v1", "boxes"); !same(answer.Root, want) {
		t.Errorf("box root %s under a forged environment, want %s", answer.Root, want)
	}
	if data := filepath.Join(local, "OpenAbstractions"); !slices.ContainsFunc(answer.Protected, func(p string) bool { return same(p, data) }) {
		t.Errorf("protected %q under a forged environment miss OA's data folder %s", answer.Protected, data)
	}
	if p := answer.Root; strings.HasPrefix(strings.ToLower(p), strings.ToLower(forged)) {
		t.Errorf("%s lies in the forged folder", p)
	}
}

// TestBoxFoldersChild is the forged-environment process of
// TestBoxFoldersIgnoreForgedEnvironment. It runs the production lookups and
// prints their answers as one JSON line.
func TestBoxFoldersChild(t *testing.T) {
	if os.Getenv(boxFoldersChild) == "" {
		t.Skip("runs only as the child of TestBoxFoldersIgnoreForgedEnvironment")
	}
	root, err := boxRoot("")
	if err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(boxFoldersAnswer{Root: root, Protected: boxProtected(root)})
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout.Write(append(append([]byte{'\n'}, line...), '\n'))
}
