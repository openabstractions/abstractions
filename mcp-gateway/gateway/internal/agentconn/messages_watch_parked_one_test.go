package agentconn

import (
	"context"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// startLongWatch starts a long watch and returns its answer channel once
// its headers session parked.
func startLongWatch(t *testing.T, ctx context.Context, b *messagesBackend, headers *claudeParkedHeadersFixture) chan gateway.MessagesWatchResult {
	t.Helper()
	result := make(chan gateway.MessagesWatchResult, 1)
	go func() {
		out, _ := b.MessagesWatch(ctx, gateway.MessagesWatchInput{Revision: parkedRevision("r1", gateway.WatchMetadata{}), WaitMs: maxWatchWaitMs})
		result <- out
	}()
	needs, finish := context.WithTimeout(t.Context(), testBound(t))
	defer finish()
	select {
	case err := <-headers.started:
		if err != nil {
			t.Fatal(err)
		}
	case out := <-result:
		t.Fatal("the long watch answered before a change", out)
	case <-needs.Done():
		t.Fatal("the long watch did not park")
	}
	return result
}

func awaitUnavailable(t *testing.T, result chan gateway.MessagesWatchResult, what string) {
	t.Helper()
	needs, finish := context.WithTimeout(t.Context(), testBound(t))
	defer finish()
	select {
	case out := <-result:
		if out.Outcome != wire.OutcomeUnavailable {
			t.Fatal(what, "answered", out)
		}
	case <-needs.Done():
		t.Fatal(what, "kept the earlier watch parked")
	}
}

// TestASecondLongWatchEndsTheFirst: one receiver keeps one parked long
// watch; a new one answers the earlier one unavailable.
func TestASecondLongWatchEndsTheFirst(t *testing.T) {
	b, headers, _ := parkedWatchFixture()
	first := startLongWatch(t, t.Context(), b, headers)
	again := &claudeParkedHeadersFixture{started: make(chan error, 1), closed: make(chan struct{})}
	b.headerSessions = func(_, _ context.Context) (headersSession, error) { return again, nil }
	ctx, cancel := context.WithCancel(t.Context())
	second := make(chan gateway.MessagesWatchResult, 1)
	go func() {
		out, _ := b.MessagesWatch(ctx, gateway.MessagesWatchInput{Revision: parkedRevision("r1", gateway.WatchMetadata{}), WaitMs: maxWatchWaitMs})
		second <- out
	}()
	awaitUnavailable(t, first, "a second long watch")
	cancel()
	<-second
}

// TestChatEndEndsAParkedWatch: the chat receiver's end answers its parked
// long watch unavailable.
func TestChatEndEndsAParkedWatch(t *testing.T) {
	b, headers, _ := parkedWatchFixture()
	lifetime, end := context.WithCancel(t.Context())
	b.chatReceiver.chatLifetime = lifetime
	result := startLongWatch(t, t.Context(), b, headers)
	end()
	awaitUnavailable(t, result, "the chat's end")
}

// TestHandoverEndsAParkedWatch: the helper's handover ends the parked long
// watches of its connection and joins them.
func TestHandoverEndsAParkedWatch(t *testing.T) {
	b, headers, _ := parkedWatchFixture()
	s := &agentStdio{}
	result := startLongWatch(t, withAgentStdio(t.Context(), s), b, headers)
	done := s.retireLocalLocked()
	awaitUnavailable(t, result, "the handover")
	if done == nil {
		t.Fatal("the handover joins no parked watch")
	}
	needs, finish := context.WithTimeout(t.Context(), testBound(t))
	defer finish()
	select {
	case <-done:
	case <-needs.Done():
		t.Fatal("the handover's join did not end")
	}
}
