//go:build windows

package agentconn

import (
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

// MCPG-A7: a helper holds the process that started it from its start, here
// the test runner, so the runtime's snapshot reads that process.
func TestLauncherHeldPinsTheProcessThatStartedIt(t *testing.T) {
	if !launcherHeld() || heldLauncher == 0 {
		t.Fatal("the launcher was not held")
	}
	if pid, err := windows.GetProcessId(heldLauncher); err != nil || int(pid) != os.Getppid() {
		t.Fatal("the held process is not the launcher", pid, err)
	}
}
