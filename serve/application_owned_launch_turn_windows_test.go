package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// ownedLauncherWithChild is the owned-launcher-with-child mode: a launcher
// that starts an agent child, which stays in the launch's job and runs
// until it is ended, writes "<launcher pid> <child pid>" to <dir>/launcher,
// and exits once its stdin closes, leaving the child running.
func ownedLauncherWithChild(dir string) {
	child := exec.Command(os.Args[0], "serve", "runtime", "--supervised", "owned-app", filepath.Join(dir, "child"))
	if err := os.MkdirAll(filepath.Join(dir, "child"), 0o700); err != nil || child.Start() != nil {
		os.Exit(4)
	}
	_ = os.WriteFile(filepath.Join(dir, "launcher"), []byte(strconv.Itoa(os.Getpid())+" "+strconv.Itoa(child.Process.Pid)), 0o600)
	io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

// processRunning reports whether the process pid still runs; one that is
// gone reads as ended.
func processRunning(pid int) bool {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	event, err := windows.WaitForSingleObject(h, 0)
	return err == nil && event == uint32(windows.WAIT_TIMEOUT)
}

// RIGHTS-R23, revocation ruling 2026-11-26 item 3: a woken turn's launch
// runs in its own supervision job, and the turn's revoke returns once the
// launcher and every process it started have exited. The launcher here ends
// when its session closes; its agent child does not, and the revoke stops
// the job at its deadline. The launch is the production owned launch.
func TestARevokedWokenTurnsLauncherAndChildHaveExitedWhenTheRevokeReturns(t *testing.T) {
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
	if session.launch == nil {
		t.Fatal("the owned launch kept no job")
	}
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

	// The turn as ownedMessageStarts.run holds it: its session closes when
	// its lifetime ends, and then it is released.
	owned := &ownedMessageStarts{}
	lifetime, cancel := context.WithCancel(t.Context())
	defer cancel()
	revoked := false
	turn, release := owned.holdTurn(messageStartTurn{}, func(context.Context) error {
		if revoked {
			return errors.New("start permit withdrawn")
		}
		return nil
	}, cancel)
	owned.attachLaunch(turn, session.launch)
	go func() {
		<-lifetime.Done()
		_ = session.Close()
		release()
	}()
	if err := owned.recheckTurns(t.Context()); err != nil || !processRunning(launcher) || !processRunning(child) {
		t.Fatalf("a recheck that passed ended the launch: %v", err)
	}
	revoked = true
	settle, stop := context.WithTimeout(t.Context(), 3*time.Second) // product wait: the revoke waits this long for the launch's job to empty, then stops it.
	defer stop()
	if err := owned.recheckTurns(settle); err != nil {
		t.Fatalf("the revoke's recheck: %v", err)
	}
	if processRunning(launcher) || processRunning(child) {
		t.Fatalf("when the revoke returned the launcher ran %v and its child %v", processRunning(launcher), processRunning(child))
	}
}
