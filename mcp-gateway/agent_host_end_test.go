package main

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A helper whose host closes stdin ends its connection even while presence
// would otherwise run for the life of the process.
func TestAgentHelperExitsWhenHostStdioCloses(t *testing.T) {
	fromHost, hostWriter := io.Pipe()
	stdio := newAgentStdio(fromHost, io.Discard, nil, nil)
	ctx := endWithAgentHost(context.Background(), stdio)

	served := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- serveAgentConnection(ctx, func(ctx context.Context) { <-ctx.Done() },
			&messagesBackend{}, func(ctx context.Context, _ gateway.Backend) error {
				close(served)
				// The local server reads EOF once the host input ends.
				_, err := io.ReadAll(stdio.localIn)
				return err
			})
	}()
	<-served
	if err := hostWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("connection end = %v, want the process context cancelled", err)
	}
}

// A successor that keeps its stdout open never pins the host's end: the host
// closing stdin closes the successor's stdin and ends the local server.
func TestAgentHostEndDoesNotWaitForOpenSuccessor(t *testing.T) {
	fromHost, hostWriter := io.Pipe()
	stdio := newAgentStdio(fromHost, io.Discard, nil, nil)
	successorIn, toSuccessor := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, successorIn) }()
	// The successor's stdout stays open for the whole test.
	stdio.routeMu.Lock()
	stdio.successor = toSuccessor
	stdio.routeMu.Unlock()
	if err := hostWriter.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stdio.hostDone:
	case <-testCaller(t).Done():
		t.Fatal("an open successor pinned the host's end")
	}
	if _, err := io.ReadAll(stdio.localIn); err != nil {
		t.Fatal("the local server did not end with the host", err)
	}
	if _, err := toSuccessor.Write([]byte("{}\n")); err == nil {
		t.Fatal("the successor's stdin stayed open after the host ended")
	}
}
