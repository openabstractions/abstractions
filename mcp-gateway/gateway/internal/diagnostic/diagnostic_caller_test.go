package diagnostic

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

// contendedHold is how long the contending writer keeps the snapshot: two
// ordinary write attempts, so one attempt alone cannot finish.
const contendedHold = 2 * attempt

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

// Delay an actual native identity walk, after its locality check, past the
// ordinary write budget. A helper started without a deadline and a caller
// with one both keep their record: opening runs under the caller alone.
func TestAgentDiagnosticDelayedIdentityWalkUsesCreatingCaller(t *testing.T) {
	for _, withCaller := range []bool{false, true} {
		name := "no-deadline"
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
						timer := time.NewTimer(contendedHold)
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
			d := New(caller, dir, program)
			if d != nil {
				defer d.close()
			}
			if !observed.Load() {
				t.Fatal("actual state identity walk was not delayed")
			}
			if d == nil {
				t.Fatal("a delayed state folder left the helper without its record")
			}
			// The first write has one ordinary attempt, which host load can
			// outlast; the record then lands with the helper's next write,
			// whose path retries within its own budget.
			rows := Read(lifetime, dir)
			for len(rows) == 0 && lifetime.Err() == nil {
				d.mu.Lock()
				d.persistWithin(finalBudget)
				d.mu.Unlock()
				rows = Read(lifetime, dir)
			}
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
				ctx, cancel = context.WithDeadline(context.Background(), time.Now())
			}
			cancel()
			var opens atomic.Int64
			stop, ok := fileid.ObserveOpens(func(string) { opens.Add(1) })
			if !ok {
				t.Fatal("identity observer already in use")
			}
			defer stop()
			if d := New(ctx, dir, program); d != nil {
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
	if d := New(caller, dir, program); d != nil {
		d.close()
		t.Fatal("caller cancelled during self-image walk accepted")
	}
	if !observed.Load() {
		t.Fatal("actual self-image walk was not reached")
	}
	if _, err := os.Stat(filepath.Join(dir, Name)); !os.IsNotExist(err) {
		t.Fatal("cancelled construction published a lifecycle record", err)
	}
}

func TestAgentDiagnosticCreatingCallerRetainsMissingAndLinkedStateRefusals(t *testing.T) {
	dir, program := diagnosticCallerFixture(t)
	caller := testCaller(t)
	t.Run("missing", func(t *testing.T) {
		if d := New(caller, filepath.Join(dir, "missing"), program); d != nil {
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
		if d := New(caller, linked, program); d != nil {
			d.close()
			t.Fatal("creating caller accepted linked state")
		}
	})
}
