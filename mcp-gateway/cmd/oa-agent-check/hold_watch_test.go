//go:build windows

package main

import (
	"context"
	"testing"
	"time"
)

// heldWatchProof is how long a held watch must stay open with no message.
const heldWatchProof = 5 * time.Second

// A stand-in of the parked long watch: a long watch with the current long
// revision waits for a change; any other answers the long revision at once.
func TestHeldWatchStaysOpenWithNoMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	call := func(ctx context.Context, name string, args map[string]any) (string, map[string]any, error) {
		if args["wait_ms"] != holdWatchMS {
			return "", map[string]any{"revision": "plain"}, nil
		}
		if args["revision"] == "w1.current" {
			<-ctx.Done()
			return "", nil, ctx.Err()
		}
		return "", map[string]any{"revision": "w1.current"}, nil
	}
	done := make(chan struct{})
	go func() { _, _ = heldWatch(ctx, call); close(done) }()
	select {
	case <-done:
		t.Fatal("the watch returned with no message; it is not held")
	case <-time.After(heldWatchProof):
	}
}
