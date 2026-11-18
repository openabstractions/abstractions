//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	var desktop uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &desktop); err != nil {
		t.Fatal(err)
	}
	image := ownedApplicationImage{program: self, pinned: true, recheck: func(context.Context) error { return nil }, close: func() error { return nil }}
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

	g := &applicationV3Gateway{owned: map[string]*ownedApplicationSession{"fixture": session}}
	g.retireReplacedOwned("fixture", session)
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
