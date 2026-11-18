//go:build linux

package releases

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// runningCopyMarker tells a copy of this test program to run until its
// standard input ends.
const runningCopyMarker = "OA_TEST_RUNNING_COPY"

// TestRunningCopy is the program runningCopy starts.
func TestRunningCopy(t *testing.T) {
	if os.Getenv(runningCopyMarker) == "" {
		return
	}
	if _, err := os.Stdout.WriteString("running\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

// runningCopy runs a copy of this test program from a new folder until the
// test ends and is its path.
func runningCopy(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "oa-copy")
	if err := os.WriteFile(path, image, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path, "-test.run=^TestRunningCopy$")
	cmd.Env = append(os.Environ(), runningCopyMarker+"=1")
	if _, err := cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	said, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(said).ReadString('\n'); err != nil || line != "running\n" {
		t.Fatalf("the copy did not start: %q, %v", line, err)
	}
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
			exited, running, err := CopyExits(ctx, path)
			if err != nil || !running || exited == nil {
				t.Fatalf("the running copy cannot be waited on: running %v, %v", running, err)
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
