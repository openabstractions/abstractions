package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"testing"
	"time"

	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	identity "github.com/openabstractions/abstraction-identity"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// dumpGoroutines writes every goroutine's stack to stderr: a runtime that
// misses its startup bound shows where it waits.
func dumpGoroutines() {
	//unchecked: a diagnostic written just before the test fails; nothing can act on a failed write
	_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 1)
}

// The runtime's startup and each call below wait for their event, the ready
// signal or the answer, bounded by runtimeWait. Startup alone took 6 to 9 s
// here; the test's former 5 s context failed healthy runs.
func TestRuntimeLogStorageFailurePreservesIndependentServices(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current platform")
	}
	options, _ := isolatedRuntime(t)
	options.out = filepath.Join(options.stateDir, "bad-log")
	if err := layout.Ensure(options.stateDir, options.out); err != nil {
		t.Fatal(err)
	}
	obstruction, err := os.Lstat(options.out)
	if err != nil || !obstruction.IsDir() {
		t.Fatalf("log obstruction: %v, %v", obstruction, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, done := make(chan struct{}), make(chan error, 1)
	go func() { done <- runRuntimeReady(ctx, options, func() error { close(ready); return nil }) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("failed log disabled runtime: %v", err)
	case <-time.After(runtimeWait):
		dumpGoroutines()
		cancel()
		t.Fatalf("runtime not ready within %v", runtimeWait)
	}
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(runtimeWait):
			t.Error("runtime did not drain")
			return
		}
		after, err := os.Lstat(options.out)
		if err != nil || !after.IsDir() || !os.SameFile(obstruction, after) {
			t.Errorf("the original log directory did not stay in place: %v, %v", after, err)
			return
		}
		if entries, err := os.ReadDir(options.out); err != nil || len(entries) != 0 {
			t.Errorf("the log obstruction changed contents: %v, %v", entries, err)
		}
	}()
	call, stop := context.WithTimeout(ctx, runtimeWait)
	defer stop()
	result, err := resolution.NewClient(options.endpoint, runtimeWait).Resolve(call, wire.ResolveRequest{Capability: "abstraction.logging", Contracts: []string{"abstraction.logging/sink@1"}, Scope: wire.ScopeLocal})
	if err != nil || result.Status != wire.ResolutionStatusResolved {
		t.Fatalf("logging sink did not resolve with disk writes stopped: %+v %v", result, err)
	}
	machine := client.New(options.endpoint)
	logger, err := machine.ResolveLoggingSink(call, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	reader, err := machine.ResolveLoggingReaderV2(call, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := logwire.ApplicationLogTarget{Selection: logwire.ApplicationLogSelectionOneApp, Program: identity.NormalizeSubjectProgram(image)}
	const message = "isolation test warning after disk writes stopped"
	if err := logger.WithContext(call).Write(logRecord(int64(logstore.LevelWarn), message, nil)); err != nil {
		t.Fatal(err)
	}
	eventually(t, runtimeWait, "own warning in logging memory", func() bool {
		page, err := reader.WithContext(call).ReadMemory(target, "", 64, 65536, false, 0)
		if err != nil || page.Outcome != logwire.HistoryPageOutcomePage {
			t.Fatalf("read own logging memory: %+v, %v", page, err)
		}
		return slices.ContainsFunc(page.Records, func(record logwire.Record) bool { return record.Msg == message })
	})

	config, err := machine.ResolveConfigReader(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = config.Read(configwire.RunOverrides{}); err != nil {
		t.Fatal(err)
	}
	jobs, err := machine.ResolveJobAcceptance(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = jobs.GetHistoryWindow(call); err != nil {
		t.Fatal(err)
	}
}
