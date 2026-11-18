package plug

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestLinuxProgramRunningSeesTheAccountsProcess: a process of this account
// running a program reads as running by the program's full path, also
// through a link to it, and as not running once it ends. A bare name is no
// answer.
func TestLinuxProgramRunningSeesTheAccountsProcess(t *testing.T) {
	ctx := t.Context()
	name := "oa-agent-" + filepath.Base(t.TempDir())
	program := filepath.Join(t.TempDir(), name)
	image, err := readSleeper(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, image, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "claude")
	if err := os.Symlink(program, link); err != nil {
		t.Fatal(err)
	}
	if running, err := ProgramRunning(ctx, program); err != nil || running {
		t.Fatalf("before it starts: running %v, %v", running, err)
	}
	if _, err := ProgramRunning(ctx, name); err == nil {
		t.Fatal("a bare name was answered")
	}
	cmd := exec.CommandContext(ctx, program, "-c", "import time; time.sleep(300)")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{program, link} {
		if running, err := ProgramRunning(ctx, p); err != nil || !running {
			t.Fatalf("%s while it runs: running %v, %v", p, running, err)
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if running, err := ProgramRunning(ctx, program); err != nil || running {
		t.Fatalf("after it ended: running %v, %v", running, err)
	}
}

// readSleeper reads a program that keeps running under any file name:
// python3. The coreutils here are one program that picks its tool by name.
func readSleeper(t *testing.T) ([]byte, error) {
	t.Helper()
	path, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3:", err)
	}
	return os.ReadFile(path)
}
