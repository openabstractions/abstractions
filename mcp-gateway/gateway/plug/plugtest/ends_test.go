package plugtest

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"testing"
	"time"
)

// standInRuntimeVariable makes this test binary a runtime that prints an
// endpoint and runs until it is ended; starterVariable makes it a test
// process that starts that runtime through StartRuntime, prints the
// runtime's PID and runs until it is ended.
const (
	standInRuntimeVariable = "OA_PLUGTEST_STANDIN_RUNTIME"
	starterVariable        = "OA_PLUGTEST_STARTER"
)

func init() {
	switch {
	case os.Getenv(standInRuntimeVariable) == "1":
		fmt.Fprintln(os.Stderr, "ABSTRACTION_RUNTIME_ENDPOINT=stand-in")
		runUntilEnded()
	case os.Getenv(starterVariable) == "1":
		self, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		dir, err := os.MkdirTemp("", "oa-plugtest-starter-")
		if err != nil {
			os.Exit(2)
		}
		cmd, _, err := StartRuntime(context.Background(), RuntimeStart{Program: self, Isolated: "starter", StateDir: dir, Operator: self, Env: []string{starterVariable + "=", standInRuntimeVariable + "=1"}})
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		fmt.Printf("PID=%d\n", cmd.Process.Pid)
		runUntilEnded()
	}
}

// runUntilEnded blocks until the process is ended.
func runUntilEnded() {
	ended := make(chan os.Signal, 1)
	signal.Notify(ended, os.Interrupt)
	<-ended
	os.Exit(0)
}

// A runtime the contract starts ends with the test process that started it,
// also when that process is killed.
func TestTheRuntimeEndsWithItsKilledStarter(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Skip("the wait takes its limit from the test's; run it with -timeout")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline.Add(-time.Until(deadline)/10))
	defer cancel()
	starter := exec.CommandContext(ctx, self, "-test.run=^$")
	starter.Env = append(os.Environ(), starterVariable+"=1")
	out, err := starter.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := starter.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		_ = starter.Process.Kill()
		t.Fatalf("the starter printed no PID: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(line, "PID=")))
	if err != nil {
		t.Fatalf("the starter printed %q", line)
	}
	if err := starter.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = starter.Wait()
	for runs(pid) {
		if ctx.Err() != nil {
			if p, err := os.FindProcess(pid); err == nil {
				_ = p.Kill()
			}
			t.Fatalf("the runtime %d still runs after its starter was killed", pid)
		}
		time.Sleep(pollEvery(t, 0))
	}
}
