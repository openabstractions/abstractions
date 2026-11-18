package plugtest

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestARuntimeThatEndsAtOnceIsReported: a runtime that exits before it
// prints its endpoint is reported at once, with its exit status and its
// last line, while the caller's context still runs.
func TestARuntimeThatEndsAtOnceIsReported(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	cmd, _, err := StartRuntime(t.Context(), RuntimeStart{Program: self, Prepare: func(c *exec.Cmd) {
		c.Args = []string{self, "-test.run=^TestRuntimeThatEndsAtOnceChild$"}
		c.Env = append(c.Env, "OA_PLUGTEST_END_AT_ONCE=1")
	}})
	if cmd != nil || err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "the name is taken") {
		t.Fatalf("an ended runtime answered %v, %v", cmd, err)
	}
	if t.Context().Err() != nil {
		t.Fatalf("the report waited for the test's end: %v after %s", err, time.Since(start))
	}
}

func TestRuntimeThatEndsAtOnceChild(t *testing.T) {
	if os.Getenv("OA_PLUGTEST_END_AT_ONCE") != "1" {
		return
	}
	fmt.Fprintln(os.Stderr, "runtime credentials: the name is taken")
	os.Exit(3)
}
