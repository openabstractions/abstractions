//go:build windows

package command

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// AccountProcesses finds a second copy of this test program: same account,
// same session, same image.
func TestAccountProcessesFindsThisProgramsOtherProcess(t *testing.T) {
	if os.Getenv("OA_TEST_ACCOUNT_PROCESS") != "" {
		os.Stdin.Read(make([]byte, 1))
		return
	}
	child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "OA_TEST_ACCOUNT_PROCESS=1")
	stdin, _ := child.StdinPipe()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer stdin.Close()
	self, _ := os.Executable()
	found := false
	for _, h := range AccountProcesses(self) {
		pid, _ := windows.GetProcessId(h)
		found = found || pid == uint32(child.Process.Pid)
		windows.CloseHandle(h)
	}
	if !found {
		t.Fatal("the child process of this account was not found")
	}
}

// A program of the same file name in another folder is not this program:
// AccountProcesses leaves it out, so it neither counts as a running
// presenter nor is waited for.
func TestAccountProcessesLeavesOutASameNamedProgramElsewhere(t *testing.T) {
	if os.Getenv("OA_TEST_ACCOUNT_PROCESS") != "" {
		os.Stdin.Read(make([]byte, 1))
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	copied := filepath.Join(t.TempDir(), filepath.Base(self))
	if err := os.WriteFile(copied, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), copied, "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "OA_TEST_ACCOUNT_PROCESS=1")
	stdin, _ := child.StdinPipe()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer stdin.Close()
	found := false
	for _, h := range AccountProcesses(self) {
		pid, _ := windows.GetProcessId(h)
		found = found || pid == uint32(child.Process.Pid)
		windows.CloseHandle(h)
	}
	if found {
		t.Fatalf("%s, a program of the same name in another folder, counts as %s", copied, self)
	}
	for _, h := range AccountProcesses(copied) {
		pid, _ := windows.GetProcessId(h)
		found = found || pid == uint32(child.Process.Pid)
		windows.CloseHandle(h)
	}
	if !found {
		t.Fatalf("%s was not found by its own path", copied)
	}
}
