package plug

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

const testSigner = "authenticode-dn-sha256:00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// TestTurnProgramStartsFromItsCheckedFile: a turn's program is held from
// its publisher check to its start, so nobody can write, rename or delete it
// in between; a program whose publisher is not the agent_host signer does
// not start.
func TestTurnProgramStartsFromItsCheckedFile(t *testing.T) {
	program := copyOfThisTest(t)
	publisher := testSigner
	changed := []string{}
	verify := verifyHeldPublisher
	t.Cleanup(func() { verifyHeldPublisher = verify })
	verifyHeldPublisher = func(*os.File) (string, error) {
		// Between the check and the start, each change of the file fails.
		if f, err := os.OpenFile(program, os.O_WRONLY, 0); err == nil {
			f.Close()
			changed = append(changed, "write")
		}
		if os.Rename(program, program+".old") == nil {
			changed = append(changed, "rename")
		}
		if os.Remove(program) == nil {
			changed = append(changed, "delete")
		}
		return publisher, nil
	}
	command := Command{Program: program, Args: []string{"-test.run=^$"}, HandsOver: true}
	if err := startTurn(t.Context(), command, nil, testSigner); err != nil {
		t.Fatalf("a held program signed by the agent_host signer: %v", err)
	}
	if len(changed) != 0 {
		t.Fatalf("the held program could change before its start: %v", changed)
	}
	publisher = "authenticode-dn-sha256:ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	if err := startTurn(t.Context(), command, nil, testSigner); err == nil {
		t.Fatal("a program of another publisher started")
	}
	link := filepath.Join(t.TempDir(), "link.exe")
	if os.Symlink(program, link) == nil {
		publisher = testSigner
		if err := startTurn(t.Context(), Command{Program: link, Args: command.Args, HandsOver: true}, nil, testSigner); err == nil {
			t.Fatal("a program reached through a link started")
		}
	}
}

// copyOfThisTest copies the unsigned test program to a new folder.
func copyOfThisTest(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "agent.exe")
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(program)
	if err == nil {
		_, err = io.Copy(out, in)
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	return program
}

// TestUnsignedPlugRefusesAProgramOfAnotherPublisher: this test program is
// an unsigned plug build. Where the manifest declares a signer, the plug
// checks the real publisher of the program it starts and refuses one that
// is unsigned or signed by another publisher. Without a declared signer the
// program is held and starts without that check.
func TestUnsignedPlugRefusesAProgramOfAnotherPublisher(t *testing.T) {
	program := copyOfThisTest(t)
	command := Command{Program: program, Args: []string{"-test.run=^$"}, HandsOver: true}
	if err := startTurn(t.Context(), command, nil, testSigner); !errors.Is(err, ErrNotDeclared) {
		t.Fatalf("an unsigned program under a declared signer: %v, want the publisher refusal", err)
	}
	if err := startTurn(t.Context(), command, nil, ""); err != nil {
		t.Fatalf("a developer's agent without a declared signer: %v", err)
	}
}

// TestRunCommandRefusesOtherPublisher: RunCommand starts the agent program
// only when its held file's publisher is the declared signer. Another
// publisher answers ErrNotDeclared and an unreadable one ErrUnavailable;
// neither starts anything. A nonzero exit is an *exec.ExitError.
func TestRunCommandRefusesOtherPublisher(t *testing.T) {
	program := copyOfThisTest(t)
	before := declared.Load()
	verify := verifyHeldPublisher
	t.Cleanup(func() { declared.Store(before); verifyHeldPublisher = verify })
	declareAgent(&registration.AgentHost{Signer: testSigner})
	ran := filepath.Join(t.TempDir(), "ran")
	command := Command{Program: program, Args: []string{"-test.run=^TestRunCommandChild$"}, Env: []string{"OA_TEST_RUN_COMMAND_CHILD=" + ran}}
	if err := RunCommand(t.Context(), command, nil, nil, nil); !errors.Is(err, ErrNotDeclared) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("an unsigned program under a declared signer: %v", err)
	}
	verifyHeldPublisher = func(*os.File) (string, error) { return "", errors.New("the signature store is busy") }
	if err := RunCommand(t.Context(), command, nil, nil, nil); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotDeclared) {
		t.Fatalf("an unreadable publisher: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a refused program ran")
	}
	verifyHeldPublisher = func(*os.File) (string, error) { return testSigner, nil }
	err := RunCommand(t.Context(), command, nil, nil, nil)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 3 {
		t.Fatalf("the declared publisher's program: %v", err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("the declared publisher's program did not run: %v", err)
	}
}

// TestRunCommandChild is RunCommand's program: it marks that it ran and
// exits with code 3.
func TestRunCommandChild(t *testing.T) {
	ran := os.Getenv("OA_TEST_RUN_COMMAND_CHILD")
	if ran == "" {
		t.Skip("runs as RunCommand's program only")
	}
	if err := os.WriteFile(ran, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	os.Exit(3)
}

// TestRunCommandEndsWithItsContext: a program that exits while its
// descendant holds its output open ends RunCommand once the caller's
// context ends.
func TestRunCommandEndsWithItsContext(t *testing.T) {
	program := copyOfThisTest(t)
	before := declared.Load()
	t.Cleanup(func() { declared.Store(before) })
	declareAgent(nil)
	dir := t.TempDir()
	release := filepath.Join(dir, "release")
	// The descendant ends on the release file; the test waits for it by
	// its PID so its folder can go.
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0o600)
		raw, _ := os.ReadFile(filepath.Join(dir, "descendant"))
		var pid int
		if _, err := fmt.Sscan(string(raw), &pid); err == nil && pid > 0 {
			if p, err := os.FindProcess(pid); err == nil {
				_, _ = p.Wait()
			}
		}
	})
	command := Command{Program: program, Args: []string{"-test.run=^TestRunCommandParent$", remainingTimeout(t)}, Env: []string{"OA_TEST_RUN_COMMAND_PARENT=" + dir}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- RunCommand(ctx, command, nil, &out, nil) }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "exited")); err == nil {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal("the program did not exit")
		case <-time.After(pollStep(t)):
		}
	}
	cancel()
	select {
	case err := <-done:
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			t.Fatalf("RunCommand: %v", err)
		}
	case <-t.Context().Done():
		t.Fatal("RunCommand waited for the descendant after its context ended")
	}
	t.Logf("output %q", strings.TrimSpace(out.String()))
}

// remainingTimeout is a -test.timeout flag for a test program this test
// starts: the time left before this test's deadline, so the program and its
// own children end by themselves when their parent is cut off.
func remainingTimeout(t *testing.T) string {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("the run-command programs need a test deadline to end by themselves")
	}
	return fmt.Sprintf("-test.timeout=%s", time.Until(deadline).Round(time.Second))
}

// pollStep is a thousandth of the test's remaining time.
func pollStep(t *testing.T) time.Duration {
	if deadline, ok := t.Deadline(); ok {
		return time.Until(deadline) / 1000
	}
	return time.Millisecond
}

// TestRunCommandParent is the program of TestRunCommandEndsWithItsContext:
// it starts a descendant that inherits its output and waits for the test's
// release file, writes a line and exits.
func TestRunCommandParent(t *testing.T) {
	dir := os.Getenv("OA_TEST_RUN_COMMAND_PARENT")
	if dir == "" {
		t.Skip("runs as RunCommand's program only")
	}
	if os.Getenv("OA_TEST_RUN_COMMAND_DESCENDANT") != "" {
		for {
			if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
				os.Exit(0)
			}
			time.Sleep(pollStep(t))
		}
	}
	self, _ := os.Executable()
	// The descendant ends at this test's own deadline even when no release
	// file comes, as after a cut-off run.
	child := exec.Command(self, "-test.run=^TestRunCommandParent$", remainingTimeout(t))
	child.Env = append(os.Environ(), "OA_TEST_RUN_COMMAND_DESCENDANT=1")
	child.Stdout = os.Stdout
	if err := child.Start(); err != nil {
		os.Exit(4)
	}
	_ = os.WriteFile(filepath.Join(dir, "descendant"), []byte(fmt.Sprint(child.Process.Pid)), 0o600)
	os.Stdout.WriteString("parent output\n")
	_ = os.WriteFile(filepath.Join(dir, "exited"), nil, 0o600)
	os.Exit(0)
}

// endProgram reads a running program as running and an exited one, not yet
// waited for, as done: the caller's end after the program's own end is
// os.ErrProcessDone.
func TestEndProgramReadsTheExitState(t *testing.T) {
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "-test.run=^TestEndProgramChild$")
	cmd.Env = append(os.Environ(), "OA_TEST_END_PROGRAM_CHILD=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	if programExited(cmd.Process.Pid) {
		t.Fatal("a running program read as exited")
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	for !programExited(cmd.Process.Pid) {
		select {
		case <-t.Context().Done():
			t.Fatal("the program did not exit")
		case <-time.After(pollStep(t)):
		}
	}
	if err := endProgram(cmd.Process); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("ending an exited program: %v", err)
	}
}

func TestEndProgramChild(t *testing.T) {
	if os.Getenv("OA_TEST_END_PROGRAM_CHILD") == "" {
		t.Skip("child of TestEndProgramReadsTheExitState")
	}
	_, _ = io.ReadAll(os.Stdin)
}

// TestStartedProgramIsComparedWithTheHeldFile: a started program that runs
// another file than the held one is named; the held one passes.
func TestStartedProgramIsComparedWithTheHeldFile(t *testing.T) {
	program, other := copyOfThisTest(t), copyOfThisTest(t)
	cmd := exec.Command(program, "-test.run=^TestEndProgramChild$")
	cmd.Env = append(os.Environ(), "OA_TEST_END_PROGRAM_CHILD=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	for _, c := range []struct {
		held string
		same bool
	}{{program, true}, {other, false}} {
		f, err := holdProgramFile(c.held)
		if err != nil {
			t.Fatal(err)
		}
		err = startedFromHeld(t.Context(), cmd.Process, f)
		f.Close()
		if (err == nil) != c.same {
			t.Fatalf("held %s: compare = %v; want same %v", c.held, err, c.same)
		}
	}
}
