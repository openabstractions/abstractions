package main

import (
	"context"
	"errors"
	"testing"

	logservice "github.com/openabstractions/abstraction-logging/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// The installed shared gateway image reads no runtime records, even when a
// rule names its program: it serves every agent host.
func TestRuntimeLogReadsRefuseTheSharedGateway(t *testing.T) {
	ctx := context.Background()
	peer := runtimeImagePeer(t, "")
	decided := 0
	decide := func(context.Context, rwire.Subject) error { decided++; return nil }
	excluded := true
	directory := &applicationDirectory{agentExcluded: func(context.Context, string, string) (bool, error) { return excluded, nil }}
	read := runtimeLogReads(directory, decide)
	if err := read(ctx, peer); !errors.Is(err, errRuntimeLogSharedGateway) || !errors.Is(err, logservice.ErrRuntimeLogRefused) || decided != 0 {
		t.Fatalf("the shared gateway image read %v after %d decisions", err, decided)
	}
	excluded = false
	if err := read(ctx, peer); err != nil || decided != 1 {
		t.Fatalf("an ordinary program read %v after %d decisions", err, decided)
	}
}
