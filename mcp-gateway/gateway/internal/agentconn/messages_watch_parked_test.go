package agentconn

import (
	"context"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// parkedWatchFixture is a connection with one chat receiver whose headers
// session parks.
func parkedWatchFixture() (*messagesBackend, *parkedHeadersFixture) {
	status := func(name string) *messagesInboxStatus {
		gate := newAgentToolAdmission()
		gate.Confirm(time.Now().Add(codexHeadersTestAdmission))
		s := &messagesInboxStatus{admission: gate}
		s.setInstance(name)
		return s
	}
	headers := &parkedHeadersFixture{started: make(chan error, 1), closed: make(chan struct{})}
	receiver := &messagesBackend{contextName: "exact-chat", status: status("chat")}
	b := &messagesBackend{status: status("source"), chatReceiver: receiver, requireChat: true,
		headerSessions: func(_, _ context.Context) (headersSession, error) {
			return headers, nil
		}}
	return b, headers
}

func TestLongWatchReleasesItsSessionOnCancel(t *testing.T) {
	b, headers := parkedWatchFixture()
	call, cancel := context.WithCancel(t.Context())
	result := make(chan gateway.MessagesWatchResult, 1)
	go func() {
		out, _ := b.MessagesWatch(call, gateway.MessagesWatchInput{Revision: parkedRevision("r1", gateway.WatchMetadata{}), WaitMs: maxWatchWaitMs})
		result <- out
	}()
	needs, finish := context.WithTimeout(t.Context(), testBound(t))
	defer finish()
	select {
	case err := <-headers.started:
		if err != nil {
			t.Fatal(err)
		}
	case <-needs.Done():
		t.Fatal("the long watch did not park")
	}
	cancel()
	select {
	case out := <-result:
		if out.Outcome != wire.OutcomeUnavailable {
			t.Fatal("a cancelled watch answered", out)
		}
	case <-needs.Done():
		t.Fatal("cancel did not end the long watch")
	}
	select {
	case <-headers.closed:
	case <-needs.Done():
		t.Fatal("cancel left the parked session open")
	}
}

func TestLongWatchWithAStaleRevisionAnswersAtOnce(t *testing.T) {
	b, _ := parkedWatchFixture()
	out, err := b.MessagesWatch(t.Context(), gateway.MessagesWatchInput{Revision: "r1", WaitMs: maxWatchWaitMs})
	if err != nil || out.Outcome != wire.OutcomePage || out.Revision != parkedRevision("r1", out.WatchMetadata) {
		t.Fatal("a stale revision did not answer the current page", out, err)
	}
}
