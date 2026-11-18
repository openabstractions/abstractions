//go:build darwin

package main

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// The supervisor forgets a launch's handoff between awaitChildExit and
// Wait: in that gap the exited child still holds its pid, so no other
// process can be under it (ID-M7). Both a child exiting during the wait and
// one exited before it are seen.
// exitedChildSettle lets /usr/bin/true exit before the wait starts. It
// matches the 0.3 s life of the other case's /bin/sleep child; true exits
// in a few milliseconds, so the margin is about a hundredfold.
const exitedChildSettle = 300 * time.Millisecond

func TestAwaitChildExitReturnsBeforeTheReap(t *testing.T) {
	for _, name := range []string{"exits during the wait", "exited before the wait"} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("/bin/sleep", "0.3")
			if name == "exited before the wait" {
				cmd = exec.Command("/usr/bin/true")
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			if name == "exited before the wait" {
				time.Sleep(exitedChildSettle)
			}
			done := make(chan struct{})
			go func() { awaitChildExit(cmd.Process.Pid); close(done) }()
			select {
			case <-done:
			case <-testWait(t):
				t.Fatal("awaitChildExit did not see the exit")
			}
			// The pid still names the unreaped child.
			if err := unix.Kill(cmd.Process.Pid, 0); err != nil {
				t.Fatalf("the exited child was reaped or its pid released: %v", err)
			}
			var status unix.WaitStatus
			if pid, err := unix.Wait4(cmd.Process.Pid, &status, unix.WNOHANG, nil); err != nil || pid != cmd.Process.Pid || !status.Exited() {
				t.Fatalf("the child is not an exited zombie: pid %d %v", pid, err)
			}
		})
	}
}
