package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// presenterFake is a session where the presenter runs only after a launch
// started it, and exits when the test says so.
type presenterFake struct {
	mu       sync.Mutex
	running  bool
	launches [][]string
	waits    []time.Duration
}

func (f *presenterFake) supervision(t *testing.T, image string, ticks int, cancel context.CancelFunc, between func(tick int)) presenterSupervision {
	tick := 0
	return presenterSupervision{
		alive: func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.running },
		image: func() (string, error) { return image, nil },
		launch: func(image, dir string, args ...string) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.launches = append(f.launches, append([]string{image, dir}, args...))
			f.running = true
			return nil
		},
		every: time.Second, most: 8 * time.Second,
		sleep: func(_ context.Context, d time.Duration) bool {
			f.waits = append(f.waits, d)
			if between != nil {
				between(tick)
			}
			tick++
			if tick > ticks {
				cancel()
				return false
			}
			return true
		},
	}
}

// With the Panel closed, the user-mode supervisor starts the installed
// presenter program, never the Panel, and starts it again after it exits:
// an app's first-use request then still has the program that draws its
// popup (the presenter's poll and present are monitor's tray presenter
// tests).
func TestSupervisorKeepsSessionPresenterRunning(t *testing.T) {
	image := filepath.Join(t.TempDir(), oasetup.PresenterImage)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &presenterFake{}
	exitAt := 3
	f.supervision(t, image, 5, cancel, func(tick int) {
		if tick == exitAt {
			f.mu.Lock()
			f.running = false
			f.mu.Unlock()
		}
	}).run(ctx)
	want := []string{image, filepath.Dir(image), "--background"}
	if len(f.launches) != 2 || !slices.Equal(f.launches[0], want) || !slices.Equal(f.launches[1], want) {
		t.Fatal("presenter not started, or not restarted after it exited", f.launches)
	}
	if filepath.Base(f.launches[0][0]) == oasetup.LegacyPresenterImage {
		t.Fatal("the supervisor started the Panel")
	}
}

// A presenter that keeps exiting is started at a doubling interval up to the
// ceiling; one that stays up resets it.
func TestSupervisorBacksOffAPresenterThatKeepsExiting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &presenterFake{}
	s := f.supervision(t, filepath.Join(t.TempDir(), oasetup.PresenterImage), 6, cancel, func(int) {
		f.mu.Lock()
		f.running = false
		f.mu.Unlock()
	})
	s.run(ctx)
	if want := []time.Duration{time.Second, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second, 8 * time.Second}; !slices.Equal(f.waits, want) {
		t.Fatal(f.waits)
	}
}

// While the desktop shell is gone every start is refused. The supervisor asks
// again at each check, logs the cause once, and starts the presenter at the
// first check after the shell is back.
func TestSupervisorStartsThePresenterWhenTheDesktopReturns(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &presenterFake{}
	s := f.supervision(t, filepath.Join(t.TempDir(), oasetup.PresenterImage), 9, cancel, nil)
	attempts, launch := 0, s.launch
	s.launch = func(image, dir string, args ...string) error {
		if attempts++; attempts <= 7 {
			return oasetup.ErrNoShell
		}
		return launch(image, dir, args...)
	}
	var lines []string
	s.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	s.run(ctx)
	for i, wait := range f.waits {
		if wait != s.every {
			t.Fatalf("check %d waited %v while the desktop was gone: %v", i, wait, f.waits)
		}
	}
	if attempts != 8 || len(f.launches) != 1 {
		t.Fatalf("%d tries, %d starts", attempts, len(f.launches))
	}
	if len(lines) != 2 || !strings.Contains(lines[0], "presenter not started") || lines[1] != "presenter started" {
		t.Fatalf("log lines %q", lines)
	}
}

// A runtime-only package has no presenter, and an upgrade in progress
// refuses the launch.
func TestSupervisorStartsNoPresenterWithoutImageOrDuringUpgrade(t *testing.T) {
	for _, mode := range []string{"absent", "upgrade"} {
		ctx, cancel := context.WithCancel(context.Background())
		f := &presenterFake{}
		s := f.supervision(t, filepath.Join(t.TempDir(), oasetup.PresenterImage), 3, cancel, nil)
		if mode == "absent" {
			s.image = func() (string, error) { return "", os.ErrNotExist }
		} else {
			s.guard = func() error { return errors.New("upgrade in progress") }
			s.launch = func(string, string, ...string) error { t.Fatal("launched during an upgrade"); return nil }
		}
		s.run(ctx)
		cancel()
		if len(f.launches) != 0 {
			t.Fatal(mode, f.launches)
		}
	}
}

// An elevated desktop shell is logged once when the supervisor finds it and
// once when the shell is unelevated again, never on every check.
func TestSupervisorLogsAnElevatedShellOnce(t *testing.T) {
	image := filepath.Join(t.TempDir(), oasetup.PresenterImage)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := &presenterFake{}
	s := f.supervision(t, image, 6, cancel, nil)
	attempts := 0
	launch := s.launch
	s.launch = func(image, dir string, args ...string) error {
		attempts++
		if attempts <= 4 {
			return fmt.Errorf("%w: %w", oasetup.ErrNoShell, oasetup.ErrShellElevated)
		}
		return launch(image, dir, args...)
	}
	s.alive = func() bool { f.mu.Lock(); defer f.mu.Unlock(); return false }
	var lines []string
	s.logf = func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }
	s.run(ctx)
	elevated, unelevated := 0, 0
	for _, line := range lines {
		if strings.Contains(line, "the desktop shell is elevated") {
			elevated++
		}
		if strings.Contains(line, "unelevated again") {
			unelevated++
		}
	}
	if attempts < 5 || elevated != 1 || unelevated != 1 {
		t.Fatalf("attempts %d, log lines %q", attempts, lines)
	}
}
