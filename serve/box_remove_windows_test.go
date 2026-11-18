//go:build windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/box"
	"github.com/openabstractions/abstraction-provider-kit/go/sandbox"
)

// TestBoxRemoveDropsAdmission runs the real command path against the
// runtime's box admission (KIT-B7, box admission ruling 2026-11-23 §8
// finding 6): 'run' starts a box, which the runtime admits; 'box remove
// <app> <folder>' ends a folder 'box grant' gave it; 'box remove <app>'
// removes the box, its profile and its folder, and the runtime drops its
// SID from admission.
func TestBoxRemoveDropsAdmission(t *testing.T) {
	base := t.TempDir()
	state, workspace, other := filepath.Join(base, "state"), filepath.Join(base, "site"), filepath.Join(base, "notes")
	for _, dir := range []string{state, workspace, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(state, "boxes")
	b, err := box.Locate(root, "box-test", workspace)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := sandbox.ProfileSID(b.Profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sandbox.ProfileExists(sid) {
			if err := sandbox.DeleteProfile(b.Profile); err != nil {
				t.Error(err)
			}
		}
	})
	endpoint := fmt.Sprintf(`\.\pipe\oa-box-remove-%d`, os.Getpid())
	admission, err := listen.OpenAdmission([]string{endpoint}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer admission.Close()
	release := admitRuntimeBoxes(runtimeFlags{stateDir: state}, admission)
	defer release()
	admits := func() bool { return slices.Contains(admission.Containers(), sid) }
	cmd := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	var out, diag bytes.Buffer
	if err := runCommand([]string{"box-test", workspace, "--program", cmd, "--state-dir", state, "--", "/c", "exit /b 0"}, &out, &diag); err != nil {
		t.Fatalf("run: %v\n%s", err, diag.String())
	}
	if strings.Contains(diag.String(), "may not answer") || !admits() {
		t.Fatalf("the runtime did not admit the box: %s", diag.String())
	}
	command := func(args ...string) (string, error) {
		var out, errs bytes.Buffer
		err := boxCommand(append(args, "--workspace", workspace, "--state-dir", state), &out, &errs)
		return out.String() + errs.String(), err
	}
	if said, err := command("grant", "box-test", other, "--read"); err != nil {
		t.Fatalf("box grant: %v %s", err, said)
	}
	said, err := command("remove", "box-test", other)
	if err != nil {
		t.Fatalf("box remove of a folder: %v %s", err, said)
	}
	if want := "box-test in site can no longer use " + other + "."; strings.TrimSpace(said) != want {
		t.Fatalf("box remove said %q, want %q", said, want)
	}
	if raw, err := os.ReadFile(filepath.Join(b.Dir, "box.json")); err != nil || strings.Contains(strings.ToLower(string(raw)), "notes") {
		t.Fatalf("the record still keeps the removed folder: %s %v", raw, err)
	}
	if _, err := command("remove", "box-test", workspace); err == nil {
		t.Fatal("the workspace was removed as a folder")
	}
	if said, err = command("remove", "box-test"); err != nil {
		t.Fatalf("box remove: %v %s", err, said)
	}
	if !strings.Contains(said, "Removed the box of box-test in site.") {
		t.Fatalf("box remove said %q", said)
	}
	if sandbox.ProfileExists(sid) {
		t.Fatal("the removed box's profile is still there")
	}
	if _, err := os.Stat(b.Dir); !os.IsNotExist(err) {
		t.Fatalf("the removed box's folder is still there: %v", err)
	}
	for deadline := time.Now().Add(10 * time.Second); admits(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the runtime still admits the removed box")
		}
	}
	for _, folder := range []string{workspace, other} {
		if holders, err := sandbox.Holders(folder, sid); err != nil || len(holders) != 0 {
			t.Fatalf("%s still names the removed box: %v %v", folder, holders, err)
		}
	}
}
