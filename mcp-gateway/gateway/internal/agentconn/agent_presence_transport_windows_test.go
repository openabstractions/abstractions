//go:build windows

package agentconn

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

// The helper's presence calls carry the end of the lease they protect as
// timeout_ms to a runtime that reads it (IPC-A1, IPC-S6): the runtime's
// handler context ends there.
func TestAgentPresenceCallsCarryTheirLeaseEnd(t *testing.T) {
	if err := identity.CanEver(listen.Program); err != nil {
		t.Skip("Program proof unavailable")
	}
	endpoint := listen.Endpoint(fmt.Sprintf("oa-test-presence-transport-%d", os.Getpid()))
	l, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	sessions := listen.Sessions(l, listen.SessionOptions{Capabilities: listen.CapabilityTimeout})
	defer sessions.Close()
	remaining := make(chan time.Duration, 2)
	go func() {
		for {
			conn, err := sessions.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				read, cancel := context.WithTimeout(context.Background(), 5*time.Second) // product wait: one request's read
				defer cancel()
				call, err := listen.ReceiveFramed(read, conn, listen.Program, 1<<20)
				if err != nil {
					return
				}
				defer call.Close()
				handler, done := wire.CallContext(context.Background(), call.Frame)
				defer done()
				left := time.Duration(-1)
				if deadline, ok := handler.Deadline(); ok {
					left = time.Until(deadline)
				}
				remaining <- left
			}()
		}
	}()
	transport := agentPresenceTransport(listen.FrameClient{Endpoint: endpoint})
	calls := []func(context.Context){
		func(lease context.Context) {
			//unchecked: the test server answers nothing; only the frame it read counts
			generatedPresenceDirectory{wire.NewApplicationsClient(transport)}.Announce(lease, wire.ApplicationPresence{Application: "oa-codex-integration", LeaseMs: agentPresenceLease.Milliseconds(), Interfaces: []wire.ApplicationInterface{}, Contexts: []wire.ApplicationContext{{Name: "chat"}}})
		},
		func(lease context.Context) {
			//unchecked: the test server answers nothing; only the frame it read counts
			messages.NewMessagesClient(transport.WithContext(lease)).InboxOpen("instance", "chat", "ready")
		},
	}
	for i, call := range calls {
		lease, cancel := context.WithTimeout(t.Context(), agentPresenceLease) // product wait: the lease a presence call protects
		call(lease)
		cancel()
		select {
		case left := <-remaining:
			if left < agentPresenceLease-10*time.Second || left > agentPresenceLease {
				t.Fatal("the runtime read no lease end", i, left)
			}
		case <-t.Context().Done():
			t.Fatal("the runtime read no call", i)
		}
	}
}
