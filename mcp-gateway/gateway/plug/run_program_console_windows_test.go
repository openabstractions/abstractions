package plug

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestAgentProgramStartsWithoutAConsoleWindow: the plug starts the agent
// program on a console of its own that has no window. A console program
// started by a helper that has no console then never opens a window on the
// person's screen. The test's own console is windowless; a program that
// shares it would also report no window, so the program reports whether it
// shares its console with another process.
func TestAgentProgramStartsWithoutAConsoleWindow(t *testing.T) {
	program := copyOfThisTest(t)
	before := declared.Load()
	t.Cleanup(func() { declared.Store(before) })
	declareAgent(nil)
	command := Command{Program: program, Args: []string{"-test.run=^TestConsoleWindowReporter$"}, Env: []string{"OA_TEST_REPORT_CONSOLE=1"}}
	var out bytes.Buffer
	if err := RunCommand(t.Context(), command, nil, &out, nil); err != nil {
		t.Fatalf("RunCommand: %v", err)
	}
	if !strings.Contains(out.String(), "console-window=none own-console=true") {
		t.Fatalf("the agent program has a console window: %q", out.String())
	}
}

// TestConsoleWindowReporter is the agent program of
// TestAgentProgramStartsWithoutAConsoleWindow: it writes whether its
// process has a console window and whether its console is its own.
func TestConsoleWindowReporter(t *testing.T) {
	if os.Getenv("OA_TEST_REPORT_CONSOLE") == "" {
		t.Skip("runs as the agent program only")
	}
	kernel32 := windows.NewLazySystemDLL("kernel32.dll")
	window, _, _ := kernel32.NewProc("GetConsoleWindow").Call()
	pids := make([]uint32, 8)
	count, _, _ := kernel32.NewProc("GetConsoleProcessList").Call(uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)))
	state := "present"
	if window == 0 {
		state = "none"
	}
	fmt.Printf("console-window=%s own-console=%t\n", state, count == 1)
}
