package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/bootstrap"
	"golang.org/x/sys/windows"
)

// The start output records which launch path ran: a delegation through the
// desktop shell writes one line, a breakaway launch writes none
// (INSTALLED-FIXTURES-LOOPBACK, CI run 46052630284).
func TestLaunchOutsideCallerJobLogsShellDelegation(t *testing.T) {
	denied := func(string, []string, uint32) error { return windows.ERROR_ACCESS_DENIED }
	started := func(string, []string, uint32) error { return nil }
	shellOK := func(string, string, ...string) error { return nil }
	shellFails := func(string, string, ...string) error { return errors.New("no shell") }
	for _, c := range []struct {
		name  string
		start func(string, []string, uint32) error
		shell func(string, string, ...string) error
		want  string
	}{
		{"breakaway", started, shellOK, ""},
		{"shell", denied, shellOK, "start: the caller's job forbids breakaway; the desktop shell started the runtime\n"},
	} {
		var log bytes.Buffer
		if err := launchOutsideCallerJob(t.Context(), `C:\oa\openabstractionsw.exe`, []string{"host"}, c.start, c.shell, &log); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if log.String() != c.want {
			t.Fatalf("%s: log %q, want %q", c.name, log.String(), c.want)
		}
	}
	var log bytes.Buffer
	calls := 0
	fallback := func(string, []string, uint32) error {
		calls++
		if calls == 1 {
			return windows.ERROR_ACCESS_DENIED
		}
		return nil
	}
	if err := launchOutsideCallerJob(t.Context(), `C:\oa\openabstractionsw.exe`, nil, fallback, shellFails, &log); err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(log.String(), "\n"); lines != 1 || !strings.Contains(log.String(), "shares the caller's job") {
		t.Fatalf("shell failure log %q", log.String())
	}
}

// A desktop shell that refuses the launch, at once or only after holding
// the call past the caller's wait, leaves the runtime to the in-job start.
func TestLaunchOutsideCallerJobFallsBackWhenShellRefuses(t *testing.T) {
	refused := fmt.Errorf("%w: ShellWindows: HRESULT 0x80070005", oasetup.ErrNoShell)
	held := make(chan struct{})
	t.Cleanup(func() { close(held) })
	for _, c := range []struct {
		name    string
		shell   func(string, string, ...string) error
		expired bool
		want    string
	}{
		{"refused at once", func(string, string, ...string) error { return refused }, false, "0x80070005"},
		{"held past the wait", func(string, string, ...string) error { <-held; return refused }, true, "did not answer"},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if c.expired {
			// The caller's wait for the shell ends while the shell holds the call.
			cancel()
		}
		inJob := false
		start := func(_ string, _ []string, flags uint32) error {
			if flags&oasetup.CreateBreakawayFromJob != 0 {
				return windows.ERROR_ACCESS_DENIED
			}
			inJob = true
			return nil
		}
		var log bytes.Buffer
		err := launchOutsideCallerJob(ctx, `C:\oa\openabstractionsw.exe`, []string{"serve", "supervisor"}, start, c.shell, &log)
		cancel()
		if err != nil || !inJob {
			t.Fatalf("%s: err %v, in-job start %v", c.name, err, inJob)
		}
		if !strings.Contains(log.String(), c.want) || !strings.Contains(log.String(), "shares the caller's job") {
			t.Fatalf("%s: log %q", c.name, log.String())
		}
	}
}

// A desktop shell that never answers holds a start only until the runtime
// answers ready: the wait then ends and nothing else is started.
func TestShellWaitEndsWhenTheRuntimeIsReady(t *testing.T) {
	for _, site := range []string{"job-breakaway", "virtualized-profile"} {
		t.Run(site, func(t *testing.T) {
			held := make(chan struct{})
			t.Cleanup(func() { close(held) })
			asked := make(chan struct{})
			shell := func(string, string, ...string) error {
				close(asked)
				<-held
				return nil
			}
			// The runtime becomes ready once the shell has been asked.
			probe := func(context.Context) (bool, error) {
				select {
				case <-asked:
					return true, nil
				default:
					return false, nil
				}
			}
			ctx := oasetup.WithReadyProbe(t.Context(), probe)
			starts := 0
			var err error
			var log bytes.Buffer
			if site == "job-breakaway" {
				start := func(_ string, _ []string, flags uint32) error {
					starts++
					return windows.ERROR_ACCESS_DENIED
				}
				err = launchOutsideCallerJob(ctx, `C:\oa\openabstractionsw.exe`, []string{"serve", "supervisor"}, start, shell, &log)
				starts-- // the refused breakaway attempt
			} else {
				root := t.TempDir()
				err = activateWindows(ctx, windowsActivation{
					launch:      func(string, ...string) error { starts++; return nil },
					executable:  func() (string, error) { return filepath.Join(root, "openabstractions.exe"), nil },
					stat:        func(string) (os.FileInfo, error) { return os.Stat(os.Args[0]) },
					refusal:     func() error { return nil },
					profile:     func() (bootstrap.ProfileView, error) { return bootstrap.ProfileView{Virtualized: true}, nil },
					shellLaunch: shell,
				})
			}
			if err != nil || starts != 0 {
				t.Fatalf("err %v, other starts %d, log %q", err, starts, log.String())
			}
			if site == "job-breakaway" && !strings.Contains(log.String(), "answered ready") {
				t.Fatalf("log %q", log.String())
			}
		})
	}
}
