package plugtest

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// exitAtOnceVariable makes this test binary a runtime that writes one line
// and stops with code 7 before it prints an endpoint.
const exitAtOnceVariable = "OA_PLUGTEST_EXIT_AT_ONCE"

func init() {
	if os.Getenv(exitAtOnceVariable) == "1" {
		fmt.Fprintln(os.Stderr, "runtime: stopping before the endpoint")
		os.Exit(7)
	}
}

// A runtime that stops before its endpoint is reported at once, with its
// exit status and what it wrote, while the caller's context is still open.
func TestARuntimeThatStopsIsReportedAtOnce(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := time.Now()
	cmd, endpoint, err := StartRuntime(ctx, RuntimeStart{
		Program: self, Isolated: "stops", StateDir: t.TempDir(), Operator: self,
		Env: []string{exitAtOnceVariable + "=1"},
	})
	if err == nil {
		_ = cmd.Process.Kill()
		t.Fatalf("a runtime that stopped gave the endpoint %q", endpoint)
	}
	if ctx.Err() != nil {
		t.Fatalf("the start waited for the context: %v", err)
	}
	for _, want := range []string{"exit status 7", "runtime: stopping before the endpoint"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the error lacks %q: %v", want, err)
		}
	}
	t.Logf("reported after %v: %v", time.Since(start), err)
}
