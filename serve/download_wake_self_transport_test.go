package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/listen"
	resclient "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	reswire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
)

// A download's wake lease reaches the runtime's own resource service through
// runtimeSelfTransport, which expects this program under this account; the
// same service refuses a client expecting another program.
func TestDownloadWakeLeaseReachesOnlyTheRuntimesOwnProgram(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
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
	if err != nil {
		t.Fatalf("the runtime's own resource service did not answer the download's lease client: %v", err)
	}
	if result.Outcome == resclient.AcquireOutcomeAcquired && result.Lease != nil {
		if _, err := leases.Release(result.Lease.ID); err != nil {
			t.Error(err)
		}
	}

	endpoint, err := resourceTableEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	transport, err := runtimeSelfTransport(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), filepath.Base(transport.Server.Program))
	if err := os.WriteFile(other, []byte("another program"), 0o700); err != nil {
		t.Fatal(err)
	}
	expected := *transport.Server
	expected.Program = other
	transport.Server = &expected
	if _, err := reswire.NewLeasesClient(transport).WithContext(call).Acquire(reswire.ResourceAwake, 0, 0); !errors.Is(err, listen.ErrServerUntrusted) {
		t.Fatalf("a client expecting another program reached the runtime's resource service: %v", err)
	}
}
