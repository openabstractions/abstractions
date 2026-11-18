package agentconn

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

// linuxEchoCandidate places a copy of this binary at the published path in
// a private folder and returns a launcher that runs the candidate as an echo.
func linuxEchoCandidate(t *testing.T) (string, func(context.Context) (*handover.Successor, error)) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "oa-claude-integration")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	image := filepath.Join(dir, "oa-claude-integration")
	copyHelperImage(t, image)
	if err := os.Chmod(image, 0o755); err != nil {
		t.Fatal(err)
	}
	return image, agentSuccessorLauncher(image, t.TempDir(), nil, append(os.Environ(), "OA_HANDOVER_ECHO_FIXTURE=1"))
}

func restoreLinuxSuccessorSeams(t *testing.T) {
	before, key := agentSuccessorBeforeStart, agentChildImageKey
	t.Cleanup(func() { agentSuccessorBeforeStart, agentChildImageKey = before, key })
}

func echoes(t *testing.T, successor *handover.Successor) {
	t.Helper()
	ping := `{"ping":1}` + "\n"
	if _, err := successor.In.Write([]byte(ping)); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(successor.Out).ReadString('\n'); err != nil || line != ping {
		t.Fatal("the started successor did not run", line, err)
	}
}

// The published successor starts from the held file: a file put at its path
// between the open and the start does not run. Started without a swap, the
// successor's image reads as the published path.
func TestAgentSuccessorLauncherStartsTheHeldFile(t *testing.T) {
	t.Run("swapped", func(t *testing.T) {
		restoreLinuxSuccessorSeams(t)
		_, launch := linuxEchoCandidate(t)
		agentSuccessorBeforeStart = func(candidate string) {
			if err := os.Rename(candidate, candidate+".swapped"); err != nil {
				t.Error(err)
			}
			if err := os.WriteFile(candidate, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
				t.Error(err)
			}
		}
		successor, err := launch(testCaller(t))
		if err != nil {
			t.Fatal(err)
		}
		defer successor.Stop()
		echoes(t, successor)
	})
	t.Run("image path", func(t *testing.T) {
		restoreLinuxSuccessorSeams(t)
		image, launch := linuxEchoCandidate(t)
		var exe string
		key := agentChildImageKey
		agentChildImageKey = func(ctx context.Context, pid int) (string, error) {
			exe, _ = os.Readlink("/proc/" + strconv.Itoa(pid) + "/exe")
			return key(ctx, pid)
		}
		successor, err := launch(testCaller(t))
		if err != nil {
			t.Fatal(err)
		}
		defer successor.Stop()
		echoes(t, successor)
		if exe != image {
			t.Fatalf("the successor's image reads %q, want %q", exe, image)
		}
	})
}

// A started process whose image is not the held file is stopped before
// anything reaches it.
func TestAgentSuccessorLauncherStopsAnotherImage(t *testing.T) {
	restoreLinuxSuccessorSeams(t)
	started := 0
	agentSuccessorBeforeStart = func(string) { started++ }
	agentChildImageKey = func(context.Context, int) (string, error) { return "another-file", nil }
	_, launch := linuxEchoCandidate(t)
	if successor, err := launch(testCaller(t)); err == nil || successor != nil || started != 1 {
		t.Fatal("a successor running another image was kept", err, started)
	}
}

// A published connector in a folder every account may write does not start.
func TestAgentSuccessorLauncherRefusesASharedFolder(t *testing.T) {
	restoreLinuxSuccessorSeams(t)
	started := 0
	agentSuccessorBeforeStart = func(string) { started++ }
	image, launch := linuxEchoCandidate(t)
	if err := os.Chmod(filepath.Dir(image), 0o777); err != nil {
		t.Fatal(err)
	}
	if successor, err := launch(testCaller(t)); err == nil || successor != nil || started != 0 {
		t.Fatal("a connector others may replace started", err, started)
	}
}
