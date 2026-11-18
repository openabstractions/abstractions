package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	"github.com/openabstractions/abstraction-identity/listen"
)

// startStopRuntime runs the runtime on options until it is ready, then stops
// it, and returns how long it took to become ready.
func startStopRuntime(t *testing.T, options runtimeFlags) time.Duration {
	t.Helper()
	return startStopRuntimeAfter(t, options, nil)
}

// startStopRuntimeAfter is startStopRuntime that runs whileReady once the
// runtime is ready and stops the runtime after it returns.
func startStopRuntimeAfter(t *testing.T, options runtimeFlags, whileReady func()) time.Duration {
	t.Helper()
	skipWithoutScreenSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready, done := make(chan struct{}), make(chan error, 1)
	started := time.Now()
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	// The runtime stops before this returns, also when whileReady or the
	// start fails the test: a runtime left running keeps its endpoints.
	stopped := false
	defer func() {
		if stopped {
			return
		}
		cancel()
		if err := awaitStopped(t, done, "runtime"); err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-ready:
	case err := <-done:
		stopped = true
		cancel()
		t.Fatalf("startup: %v", err)
	case <-testWait(t):
		dumpGoroutines()
		t.Fatal("runtime not ready by the test's deadline")
	}
	took := time.Since(started)
	if whileReady != nil {
		whileReady()
	}
	stopped = true
	cancel()
	if err := awaitStopped(t, done, "runtime"); err != nil {
		t.Fatal(err)
	}
	return took
}

// readConfigAsTheRuntime reads a configuration key as the runtime's own
// program, which this test process is. Its decision saves the program's
// image pin, which the runtime's own helpers otherwise save at their first
// call, at a time no start waits for. Once it returns, the pin is saved.
func readConfigAsTheRuntime(t *testing.T, options runtimeFlags) {
	t.Helper()
	calls, endCalls := testWaitContext(t, context.Background())
	defer endCalls()
	transport := listen.FrameClient{Endpoint: options.configEndpoint, Server: fixtureServer(options.configEndpoint), MaxFrame: 1 << 20}.WithContext(calls)
	if result, err := wire.NewConfigReaderV2Client(transport).Read([]string{"messages_start_questions"}); err != nil || result.Outcome != wire.ReadOutcomeRead {
		t.Fatal("the runtime's own program could not read its configuration", result, err)
	}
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
// install check of 2026-11-28. A second start writes nothing. The first
// start ends after the runtime's own program has made a call, which saves
// that program's image pin once.
func TestFirstStartWritesRightsPolicyInFewEdits(t *testing.T) {
	options, _ := isolatedRuntime(t)
	took := startStopRuntimeAfter(t, options, func() { readConfigAsTheRuntime(t, options) })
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

// A start repeats the runtime's defaults, installation and declared rules
// without a person. A repeat that changes no answer writes nothing: two
// starts in a row leave the rights file byte for byte as it was. The first
// start ends after the runtime's own program has made a call, which saves
// that program's image pin once; every later start makes the same call and
// writes nothing.
func TestRepeatedStartsLeaveTheRightsFileByteEqual(t *testing.T) {
	options, _ := isolatedRuntime(t)
	path := filepath.Join(options.stateDir, "rights", "decisions.json")
	startStopRuntimeAfter(t, options, func() { readConfigAsTheRuntime(t, options) })
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for start := 2; start <= 3; start++ {
		startStopRuntimeAfter(t, options, func() { readConfigAsTheRuntime(t, options) })
		again, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("start %d rewrote the rights file:\nbefore %s\nafter  %s", start, first, again)
		}
	}
}
