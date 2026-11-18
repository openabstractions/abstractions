package agentconn

import (
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/bootstrap"
	"github.com/openabstractions/abstraction-facade/go/runtime/readyhint"
)

// TestAWakeWithoutANewRuntimeAdmitsNothingNew: a ready signal on the
// endpoint a chat's calls go to, with no runtime there that proves itself,
// is re-proved and counts no new runtime, so no parked chat admits again.
func TestAWakeWithoutANewRuntimeAdmitsNothingNew(t *testing.T) {
	var logs lockedBuffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	endpoint := wakeTestEndpoint(t)
	ctx, cancel := context.WithCancel(t.Context())
	changes := startAgentRuntimeChanges(ctx, func(context.Context) (bootstrap.Selection, error) {
		return bootstrap.Selection{Endpoint: endpoint, EndpointFromEnvironment: true}, nil
	})
	t.Cleanup(func() { cancel(); <-changes.done })
	for !strings.Contains(string(logs.Bytes()), "readiness pulse unverified") {
		if err := readyhint.PublishRuntimeReady(t.Context(), endpoint); err != nil {
			t.Fatal(err)
		}
		select {
		case <-t.Context().Done():
			t.Fatalf("no wake was re-proved: %s", string(logs.Bytes()))
		case <-changes.done:
			t.Fatalf("the watch ended: %s", string(logs.Bytes()))
		case <-time.After(wakeTestShare(t)):
		}
	}
	if n := changes.generation(); n != 0 {
		t.Fatalf("a wake with no runtime counted %d runtimes", n)
	}
}

func wakeTestShare(t *testing.T) time.Duration {
	if deadline, ok := t.Deadline(); ok {
		return max(time.Until(deadline)/1000, time.Millisecond)
	}
	return time.Millisecond
}
