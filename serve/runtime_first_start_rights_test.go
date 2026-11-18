package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// startStopRuntime runs the runtime on options until it is ready, then stops
// it, and returns how long it took to become ready.
func startStopRuntime(t *testing.T, options runtimeFlags) time.Duration {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	started := time.Now()
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-time.After(runtimeWait):
		dumpGoroutines()
		cancel()
		t.Fatalf("runtime not ready within %v", runtimeWait)
	}
	took := time.Since(started)
	cancel()
	if err := awaitStopped(t, done, "runtime"); err != nil {
		t.Fatal(err)
	}
	return took
}

// rightsPolicyState reads the runtime's rights policy file: its write count
// (the order sequence counts each write after the first) and its rules.
func rightsPolicyState(t *testing.T, options runtimeFlags) (int64, []struct {
	Subject struct{ Program string }
	Action  string
	Why     string
}) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(options.stateDir, "rights", "decisions.json"))
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Order *struct{ Sequence int64 }
		Rules []struct {
			Subject struct{ Program string }
			Action  string
			Why     string
		}
	}
	if err := json.Unmarshal(data, &policy); err != nil || policy.Order == nil {
		t.Fatalf("rights policy: %v", err)
	}
	return policy.Order.Sequence + 1, policy.Rules
}

// A fresh account's first start registers the runtime's actions in one edit
// and writes its installation rules in one edit, before it listens. One
// synced write per action and rule (97 on 0.9.0) kept a fresh standard
// account's first model list past its 30 s budget in the Windows Sandbox
// install check of 2026-11-28. A second start writes nothing.
func TestFirstStartWritesRightsPolicyInFewEdits(t *testing.T) {
	options, _ := isolatedRuntime(t)
	took := startStopRuntime(t, options)
	writes, rules := rightsPolicyState(t, options)
	programs := map[string]bool{}
	installed := 0
	for _, rule := range rules {
		if rule.Why == installationWhy {
			installed++
			programs[rule.Subject.Program] = true
		}
	}
	if installed < 10 {
		t.Fatalf("the first start installed %d rules", installed)
	}
	// One edit creates the ordered policy, one registers the actions, one
	// writes the installation rules; the bound leaves one per program and two
	// more for other first-start edits such as registered-self rules.
	if bound := int64(2 + len(programs) + 2); writes > bound {
		t.Fatalf("the first start wrote the rights policy %d times for %d installation rules of %d programs; at most %d",
			writes, installed, len(programs), bound)
	}
	t.Logf("first start: ready in %v, %d policy writes, %d installation rules", took, writes, installed)
	startStopRuntime(t, options)
	if again, _ := rightsPolicyState(t, options); again != writes {
		t.Fatalf("a second start wrote the rights policy %d more times", again-writes)
	}
}
