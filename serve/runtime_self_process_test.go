//go:build !windows

package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	reswire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
)

// selfProcessChild names, in a re-run copy of this test binary, how the copy
// was started: "replaced" when it replaces its own program file before its
// runtime starts, "link" when it was started through a link.
const selfProcessChild = "OA_TEST_SELF_PROCESS_CHILD"

// A runtime whose program file a package update replaced while it runs still
// takes an awake lease and reads a setting from its own services.
func TestRuntimeReachesItselfAfterItsFileWasReplaced(t *testing.T) {
	if os.Getenv(selfProcessChild) == "replaced" {
		replaceOwnProgram(t)
		runtimeReachesItself(t)
		return
	}
	if runtime.GOOS != "linux" {
		t.Skip("a running program's replaced file changes its proof on Linux")
	}
	runSelfProcessChild(t, "replaced", false)
}

// A runtime started through a link takes an awake lease and reads a setting
// from its own services.
func TestRuntimeReachesItselfStartedThroughALink(t *testing.T) {
	if os.Getenv(selfProcessChild) == "link" {
		runtimeReachesItself(t)
		return
	}
	runSelfProcessChild(t, "link", true)
}

// runSelfProcessChild runs this test again in a copy of the test binary,
// through a link to that copy when link is set.
func runSelfProcessChild(t *testing.T, mode string, link bool) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	self := testProgram(t)
	dir := t.TempDir()
	program := filepath.Join(dir, "serve-self.test")
	copySelfProgram(t, self, program)
	started := program
	if link {
		started = filepath.Join(t.TempDir(), "serve-link.test")
		if err := os.Symlink(program, started); err != nil {
			t.Fatal(err)
		}
	}
	deadline := testWaitDeadline(t)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, started, "-test.run=^"+t.Name()+"$", "-test.v", "-test.timeout="+time.Until(deadline).Round(time.Second).String())
	cmd.Env = append(os.Environ(), selfProcessChild+"="+mode)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
		t.Fatalf("the runtime started as %s did not reach itself: %v\n%s", mode, err, out)
	}
}

// replaceOwnProgram puts a new file at this program's path while it runs, as
// a package update does.
func replaceOwnProgram(t *testing.T) {
	self := testProgram(t)
	next := self + ".next"
	copySelfProgram(t, self, next)
	if err := os.Rename(next, self); err != nil {
		t.Fatal(err)
	}
}

func copySelfProgram(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// runtimeReachesItself starts a runtime in this process, then takes an awake
// lease and reads a setting through the runtime's own clients.
func runtimeReachesItself(t *testing.T) {
	options, _ := isolatedRuntime(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		cancel()
		t.Fatalf("startup: %v", err)
	case <-wakeLeaseWait(t):
		cancel()
		t.Fatal("runtime not ready by the test's deadline")
	}
	t.Cleanup(func() {
		cancel()
		if err := awaitWakeRuntimeStopped(t, done); err != nil {
			t.Error(err)
		}
	})

	call, stop := context.WithDeadline(context.Background(), testWaitDeadline(t))
	defer stop()
	leases := runtimeLeases(options, func(err error) { t.Errorf("lease binding: %v", err) }).WithContext(call)
	result, err := leases.Acquire(reswire.ResourceAwake, 0, 0)
	if err != nil || result.Outcome != resclient.AcquireOutcomeAcquired || result.Lease == nil {
		t.Fatalf("awake lease from the runtime's own resource service: %+v, %v", result, err)
	}
	if _, err := leases.Release(result.Lease.ID); err != nil {
		t.Error(err)
	}

	reader, err := runtimeConfigClient(options)
	if err != nil {
		t.Fatal(err)
	}
	read, err := reader.ReadTypedContext(call, []string{"messages_start_questions"})
	if err != nil || read.Outcome != wire.ReadOutcomeRead || len(read.Entries) != 1 {
		t.Fatalf("setting from the runtime's own settings service: %+v, %v", read, err)
	}
}
