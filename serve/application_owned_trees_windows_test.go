//go:build oa_identitytest && windows

package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"golang.org/x/sys/windows"
)

// An update replaces the host of an application. The replaced host ends, the
// process it started keeps its PID and creation time in the application's
// hold, and the person's Turn off of the app on the Apps page ends it.
func TestUpdatedHostKeepsItsChildUntilTurnOff(t *testing.T) {
	u := newPersonFolderUpdateBuilt(t, map[string]identity.Code{}, runnableAgentBuilds(t))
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
	binding := ownedApplicationBinding{application: fixturePanelApp, account: user.User.Sid.String(), desktop: "windows:" + strconv.FormatUint(uint64(desktop), 10),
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
	before := processCreated(t, child)
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(launcher))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(h)
	c, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(child))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(c)

	g := &applicationV3Gateway{life: t.Context(), owned: map[string]*ownedApplicationSession{fixturePanelApp: session}}
	g.followTurnOff(u.run.d)
	g.retireReplacedOwned(fixturePanelApp, session, oasetup.ErrHeldProgramReplaced)
	waitHandle(t, h, "the replaced host did not end after its channel closed")
	if !processRunning(child) || !processCreated(t, child).Equal(before) {
		t.Fatal("the update ended or replaced the process the host started")
	}
	g.mu.Lock()
	held := len(g.held[fixturePanelApp])
	g.mu.Unlock()
	if held != 1 {
		t.Fatalf("the application holds %d trees after its host update, want 1", held)
	}

	if out := u.run.d.changeApplicationV3(u.run.ctx, u.run.f.panel, fixturePanelApp, u.revision(t), "remove_person"); out.Outcome != wire.ApplicationOutcomeApplied {
		t.Fatalf("Turn off: %+v", out)
	}
	waitHandle(t, c, "Turn off left the process the replaced host started running")
}

// waitHandle waits for h within the test's deadline.
func waitHandle(t *testing.T, h windows.Handle, failure string) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		windows.WaitForSingleObject(h, windows.INFINITE)
		close(ended)
	}()
	select {
	case <-ended:
	case <-t.Context().Done():
		t.Fatal(failure)
	}
}
