//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// The runtime's own instance runs from a program in a person's folder. Until
// the instance runs, the image hold refuses a rename; once it runs, an update
// can move the file aside, and a write to the file stays refused at either
// name. A new file at the old path is a replaced program.
func TestAnOwnedInstancesFileCanBeMovedAsideOnceItRuns(t *testing.T) {
	// The owned start runs the program in this account's desktop session,
	// whose runtime refuses to start while that shell runs elevated.
	if desktopShellElevated() {
		t.Skip("not run: this account's desktop shell is elevated")
	}
	self := testProgram(t)
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	folder, work := t.TempDir(), t.TempDir()
	program := filepath.Join(folder, "owned-helper.exe")
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	held, err := oasetup.OpenHeldApplicationImage(t.Context(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	held.Pinned = true
	aside := program + ".previous"
	if err := os.Rename(program, aside); err == nil {
		t.Fatal("the file was renamed while the hold before the start kept it")
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var desktop uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &desktop); err != nil {
		t.Fatal(err)
	}
	binding := ownedApplicationBinding{application: "fixture", account: user.User.Sid.String(), desktop: "windows:" + strconv.FormatUint(uint64(desktop), 10),
		runtimeEpoch: "epoch", manifestRevision: "revision", imageCode: "code"}
	session, err := startOwnedApplication(t.Context(), held.OwnedImage(), binding, []string{"serve", "runtime", "--supervised", "owned-launcher-with-child", work},
		func(context.Context, ownedApplicationBinding) error { return nil })
	if err != nil {
		if strings.Contains(err.Error(), "virtualized") {
			t.Skipf("this test runs in a packaged app's virtualized profile, where no owned launch is allowed: %v", err)
		}
		t.Fatal(err)
	}
	defer session.Close()
	var launcher, child int
	if _, err := fmt.Sscan(waitTestFile(t, filepath.Join(work, "launcher")), &launcher, &child); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, pid := range []int{launcher, child} {
			if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
				windows.TerminateProcess(h, 1)
				windows.CloseHandle(h)
			}
		}
	}()
	if _, err := os.OpenFile(program, os.O_WRONLY, 0); err == nil {
		t.Fatal("a write to the running instance's file was allowed")
	} else if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Logf("the write was refused: %v", err)
	}
	if err := os.Rename(program, aside); err != nil {
		t.Fatalf("an update could not move the running instance's file aside: %v", err)
	}
	if _, err := os.OpenFile(aside, os.O_WRONLY, 0); err == nil {
		t.Fatal("a write to the moved file of the running instance was allowed")
	}
	if err := held.Recheck(t.Context()); !heldProgramGone(err) {
		t.Fatalf("the check of a program moved away with nothing at its path answered %v", err)
	}
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := held.Recheck(t.Context()); !errors.Is(err, oasetup.ErrHeldProgramReplaced) {
		t.Fatalf("the check of a program with a new file at its path answered %v", err)
	}
}
