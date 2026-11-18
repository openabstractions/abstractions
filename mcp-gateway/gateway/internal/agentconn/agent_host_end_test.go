package agentconn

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
	stdio := newAgentStdio(fromHost, io.Discard, nil, nil, false, nil)
	ctx := endWithAgentHost(context.Background(), stdio)

	served := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- serveAgentConnection(ctx, func(ctx context.Context) { <-ctx.Done() },
			&messagesBackend{}, func(ctx context.Context, _ gateway.Backend) error {
				close(served)
				// The local server reads EOF once the host input ends.
				_, err := io.ReadAll(stdio.Transport().Reader)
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
