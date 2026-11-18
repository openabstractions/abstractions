//go:build windows

package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/windows"
)

// When a package replaced the program of the runtime's own instance, the
// runtime closes the instance's channel. The old helper ends itself, and a
// process it started keeps running. The launch is the production owned
// launch, in its own supervision job.
func TestAReplacedOwnedInstancesChildSurvivesTheSwap(t *testing.T) {
	requireOwnedLaunchBreakawayHere(t)
	dir := t.TempDir()
	self := testProgram(t)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var desktop uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &desktop); err != nil {
		t.Fatal(err)
	}
	image := oasetup.OwnedApplicationImage{Program: self, Pinned: true, Recheck: func(context.Context) error { return nil }, Close: func() error { return nil }}
	binding := ownedApplicationBinding{application: "fixture", account: user.User.Sid.String(), desktop: "windows:" + strconv.FormatUint(uint64(desktop), 10),
		runtimeEpoch: "epoch", manifestRevision: "revision", imageCode: "code"}
	session, err := startOwnedApplication(t.Context(), image, binding, []string{"serve", "runtime", "--supervised", "owned-launcher-with-child", dir},
		func(context.Context, ownedApplicationBinding) error { return nil })
	if err != nil {
		if strings.Contains(err.Error(), "virtualized") {
			t.Skipf("this test runs in a packaged app's virtualized profile, where no owned launch is allowed: %v", err)
		}
		t.Fatal(err)
	}
	defer session.Close()
	var launcher, child int
	if _, err := fmt.Sscan(waitTestFile(t, filepath.Join(dir, "launcher")), &launcher, &child); err != nil {
		t.Fatal(err)
	}
	waitTestFile(t, filepath.Join(dir, "child", "app-ready"))
	defer func() {
		for _, pid := range []int{launcher, child} {
			if h, err := windows.OpenProcess(windows.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
				windows.TerminateProcess(h, 1)
				windows.CloseHandle(h)
			}
		}
	}()
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(launcher))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)

	g := &applicationV3Gateway{life: t.Context(), owned: map[string]*ownedApplicationSession{"fixture": session}}
	g.retireReplacedOwned("fixture", session, oasetup.ErrHeldProgramReplaced)
	if _, still := g.owned["fixture"]; still {
		t.Fatal("the replaced instance stayed the runtime's own")
	}
	// The old helper ends itself once its channel closed, within the test's deadline.
	ended := make(chan struct{})
	go func() {
		windows.WaitForSingleObject(h, windows.INFINITE)
		close(ended)
	}()
	select {
	case <-ended:
	case <-t.Context().Done():
		t.Fatal("the old helper did not end after its channel closed")
	}
	if !processRunning(child) {
		t.Fatal("the swap ended the process the old helper started")
	}
}

// An update moved the program of the runtime's own instance aside and the new
// file is not there yet, or the moved file's attributes changed. The check of
// the held file refuses with an error of its own, and the next start ends the
// instance and starts what is there now.
func TestAnOwnedInstanceEndsWhenItsHeldFileChangedOrMoved(t *testing.T) {
	for _, refusal := range []error{
		oasetup.ErrHeldProgramChanged,
		fs.ErrNotExist,
	} {
		t.Run(refusal.Error(), func(t *testing.T) {
			f := newApplicationV3GatewayFixture(t)
			f.s.guard = func(context.Context, ownedApplicationBinding) error { return refusal }
			k, err := f.g.load(t.Context(), nil, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			var started atomic.Int32
			f.g.directory.startAttempt = func(string, bool) { started.Add(1) }
			s, _, _ := f.g.beginIntegrationHost(t.Context(), f.subject.Account, func() (string, bool) { return "desktop", true }, k)
			if s == f.s {
				t.Fatal("a call was given the instance whose held file the check refused")
			}
			if _, still := f.g.owned["fixture"]; still {
				t.Fatal("the instance whose held file the check refused stayed the runtime's own")
			}
			select {
			case <-f.s.done:
			default:
				t.Fatal("the instance whose held file the check refused kept its channel")
			}
			if started.Load() != 1 {
				t.Fatalf("the start ran %d times after the instance ended", started.Load())
			}
		})
	}
}

// A check that could not read the held file proves no change: the instance
// stays, and its chats with it.
func TestAnOwnedInstanceStaysWhenItsHeldFileCouldNotBeRead(t *testing.T) {
	f := newApplicationV3GatewayFixture(t)
	f.s.guard = func(context.Context, ownedApplicationBinding) error { return windows.ERROR_SHARING_VIOLATION }
	k, err := f.g.load(t.Context(), nil, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := f.g.beginIntegrationHost(t.Context(), f.subject.Account, func() (string, bool) { return "desktop", true }, k)
	if err != nil || s != f.s {
		t.Fatalf("an unreadable file ended the running instance: %v", err)
	}
	select {
	case <-f.s.done:
		t.Fatal("an unreadable file closed the instance's channel")
	default:
	}
}
