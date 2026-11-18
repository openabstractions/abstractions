//go:build linux

package releases

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// runningCopy runs a copy of sleep from a new folder until the test ends and
// is its path.
func runningCopy(t *testing.T) string {
	t.Helper()
	image, err := os.ReadFile("/bin/sleep")
	if err != nil {
		t.Skip("no /bin/sleep:", err)
	}
	path := filepath.Join(t.TempDir(), "oa-copy")
	if err := os.WriteFile(path, image, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, "100000")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return path
}

// TestLinuxCopyExitsWaitEndsWithTheCallerAndNeverGuessesAnEnd: the wait for
// a running copy ends when the caller's context ends, and a wait that fails
// ends too; in both cases the process still runs and exited stays open.
func TestLinuxCopyExitsWaitEndsWithTheCallerAndNeverGuessesAnEnd(t *testing.T) {
	for _, c := range []struct {
		name string
		poll func([]unix.PollFd) (int, error)
	}{
		{"caller ends", nil},
		{"poll fails", func([]unix.PollFd) (int, error) { return 0, unix.EIO }},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := runningCopy(t)
			ended := make(chan struct{})
			copyExitsEnded = func() { close(ended) }
			saved := pollProcesses
			if c.poll != nil {
				pollProcesses = c.poll
			}
			t.Cleanup(func() { copyExitsEnded, pollProcesses = nil, saved })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var exited <-chan struct{}
			for exited == nil {
				var running bool
				var err error
				exited, running, err = CopyExits(ctx, path)
				if err != nil {
					t.Fatal(err)
				}
				if running && exited == nil {
					t.Fatal("the running copy cannot be waited on")
				}
			}
			if c.poll == nil {
				cancel()
			}
			select {
			case <-ended:
			case <-t.Context().Done():
				t.Fatal("the wait did not end")
			}
			select {
			case <-exited:
				t.Fatal("exited closed while the copy still runs")
			default:
			}
		})
	}
}
