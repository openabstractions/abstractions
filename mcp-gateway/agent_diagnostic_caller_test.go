package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
)

func diagnosticCallerFixture(t *testing.T) (string, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Ensure(dir); err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return dir, program
}

// Delay an actual native identity walk, after its locality check. The ordinary
// host budget remains a refusal; a live test caller owns the longer fixture.
func TestAgentDiagnosticDelayedIdentityWalkUsesCreatingCaller(t *testing.T) {
	for _, withCaller := range []bool{false, true} {
		name := "ordinary-budget"
		if withCaller {
			name = "creating-caller"
		}
		t.Run(name, func(t *testing.T) {
			dir, program := diagnosticCallerFixture(t)
			lifetime := testCaller(t)
			caller := context.Background()
			if withCaller {
				caller = lifetime
			}
			var once sync.Once
			var observed atomic.Bool
			stop, ok := fileid.ObserveOpens(func(path string) {
				if filepath.Clean(path) == filepath.Clean(dir) {
					once.Do(func() {
						observed.Store(true)
						timer := time.NewTimer(2 * agentDiagnosticAttempt)
						defer timer.Stop()
						select {
						case <-timer.C:
						case <-lifetime.Done():
						}
					})
				}
			})
			if !ok {
				t.Fatal("identity observer already in use")
			}
			defer stop()
			d := newAgentDiagnostic(caller, dir, program)
			if d != nil {
				defer d.close()
			}
			if !observed.Load() {
				t.Fatal("actual state identity walk was not delayed")
			}
			if !withCaller {
				if d != nil {
					t.Fatal("ordinary construction accepted its expired identity budget")
				}
				if _, err := os.Stat(filepath.Join(dir, agentDiagnosticName)); !os.IsNotExist(err) {
					t.Fatal("refused construction published a lifecycle record", err)
				}
				return
			}
			if d == nil {
				t.Fatal("live creating caller did not retain its identity walk")
			}
			rows := readAgentDiagnostics(lifetime, dir)
			if len(rows) != 1 || rows[0].PID != os.Getpid() || rows[0].Phase != "started" || rows[0].Cause != "unproved" || len(rows[0].ImageSHA256) != 64 {
				t.Fatal("actual lifecycle snapshot unavailable", rows)
			}
		})
	}
}

func TestAgentDiagnosticEndedCallerOpensNothing(t *testing.T) {
	for _, expired := range []bool{false, true} {
		name := "cancelled"
		if expired {
			name = "expired"
		}
		t.Run(name, func(t *testing.T) {
			dir, program := diagnosticCallerFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			if expired {
				cancel()
				ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			}
			cancel()
			var opens atomic.Int64
			stop, ok := fileid.ObserveOpens(func(string) { opens.Add(1) })
			if !ok {
				t.Fatal("identity observer already in use")
			}
			defer stop()
			if d := newAgentDiagnostic(ctx, dir, program); d != nil {
				d.close()
				t.Fatal("ended creating caller accepted")
			}
			if n := opens.Load(); n != 0 {
				t.Fatal("ended creating caller opened native paths", n)
			}
		})
	}
}

func TestAgentDiagnosticCallerCancelledDuringImageWalkPublishesNothing(t *testing.T) {
	dir, program := diagnosticCallerFixture(t)
	caller, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	var observed atomic.Bool
	stop, ok := fileid.ObserveOpens(func(path string) {
		if filepath.Clean(path) == filepath.Clean(program) {
			observed.Store(true)
			cancel()
		}
	})
	if !ok {
		t.Fatal("identity observer already in use")
	}
	defer stop()
	if d := newAgentDiagnostic(caller, dir, program); d != nil {
		d.close()
		t.Fatal("caller cancelled during self-image walk accepted")
	}
	if !observed.Load() {
		t.Fatal("actual self-image walk was not reached")
	}
	if _, err := os.Stat(filepath.Join(dir, agentDiagnosticName)); !os.IsNotExist(err) {
		t.Fatal("cancelled construction published a lifecycle record", err)
	}
}

func TestAgentDiagnosticCreatingCallerRetainsMissingAndLinkedStateRefusals(t *testing.T) {
	dir, program := diagnosticCallerFixture(t)
	caller := testCaller(t)
	t.Run("missing", func(t *testing.T) {
		if d := newAgentDiagnostic(caller, filepath.Join(dir, "missing"), program); d != nil {
			d.close()
			t.Fatal("creating caller accepted missing state")
		}
	})
	t.Run("linked", func(t *testing.T) {
		linked := filepath.Join(t.TempDir(), "linked-state")
		if err := os.Symlink(dir, linked); err != nil {
			if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
				t.Skip("native user cannot create a directory symlink")
			}
			t.Fatal(err)
		}
		if d := newAgentDiagnostic(caller, linked, program); d != nil {
			d.close()
			t.Fatal("creating caller accepted linked state")
		}
	})
}
