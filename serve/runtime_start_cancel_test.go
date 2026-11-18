package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/go/privatedir/privatetest"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// A runtime whose caller stops it while a start step holds ends its start
// when that step returns: it binds no endpoint and never reports ready.
func TestRuntimeStartEndsAfterTheHeldStepWhenCancelled(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on this transport")
	}
	owned, err := fileid.Resolve(t.Context(), fileid.Self, privatetest.Dir(t), fileid.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(owned.Path(), "private")
	if err := layout.Ensure(state, state); err != nil {
		t.Fatal(err)
	}
	writeStateFile(t, filepath.Join(state, "credentials", credentialsBackendFile), "file-0600\n")
	writeStateFile(t, filepath.Join(state, "inference", inferenceHostsFile), `{"local": []}`)
	options, err := parseTestRuntime(t, []string{"--isolated", fmt.Sprintf("start-cancel-%d-%d", os.Getpid(), gatedRuntimeSeq.Add(1)), "--state-dir", state}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	_, _, namespace, err := credentialsEndpoints(options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeStoreItems(t, namespace) })

	held, release := make(chan struct{}), make(chan struct{})
	listened := make(chan struct{}, 1)
	composed, listening := runtimeApplicationsComposed, runtimeListening
	t.Cleanup(func() { runtimeApplicationsComposed, runtimeListening = composed, listening })
	runtimeApplicationsComposed = func(dir string, h *applicationsHost) {
		if dir == state {
			close(held)
			<-release
		}
	}
	runtimeListening = func(dir string) {
		if dir == state {
			listened <- struct{}{}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runRuntimeReady(ctx, options, func() error { t.Error("the stopped start reported ready"); return nil })
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("the start ended before the held step: %v", err)
	case <-testWait(t):
		t.Fatal("the start did not reach the held step")
	}
	cancel()
	close(release)
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the stopped start ended with %v", err)
		}
	case <-testWait(t):
		t.Fatal("the stopped start did not end")
	}
	select {
	case <-listened:
		t.Fatal("the stopped start went on to bind its endpoints")
	default:
	}
}
