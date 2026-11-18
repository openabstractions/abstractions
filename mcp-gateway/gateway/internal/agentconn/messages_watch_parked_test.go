package agentconn

import (
	"context"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	waitwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/responderwait"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// parkedWatchFixture is a connection with one chat receiver whose headers
// session parks; change ends the parked Asks observation with one choice.
func parkedWatchFixture() (*messagesBackend, *claudeParkedHeadersFixture, chan struct{}) {
	status := func(name string) *messagesInboxStatus {
		gate := newAgentToolAdmission()
		gate.Confirm(time.Now().Add(codexHeadersTestAdmission))
		s := &messagesInboxStatus{admission: gate}
		s.setInstance(name)
		return s
	}
	responder := &asksWakeResponder{}
	headers := &claudeParkedHeadersFixture{started: make(chan error, 1), closed: make(chan struct{})}
	change := make(chan struct{})
	receiver := &messagesBackend{contextName: "exact-chat", status: status("chat")}
	b := &messagesBackend{status: status("source"), chatReceiver: receiver, requireChat: true, asksAnswering: true,
		asksAccess: func(context.Context) (string, error) { return "permitted", nil },
		responder:  func(context.Context) (gateway.AsksResponder, error) { return responder, nil },
		headerSessions: func(_, _ context.Context) (headersSession, error) {
			return headers, nil
		},
		openResponderObserve: func(setup, lifetime context.Context) (*asksObserver, error) {
			owner, stop := context.WithCancel(lifetime)
			session := claudeAsksFixtureSession{&fixtureResponderObserveSession{negotiated: true,
				ResponderWaitDispatcher: &waitwire.ResponderWaitDispatcher{HandlerFor: func(request context.Context) waitwire.ResponderWait {
					return claudeAsksSignal{request, change, func() {
						responder.choices = []asks.AnswerableChoice{{ID: "choice"}}
					}}
				}}}}
			o := &asksObserver{session: session, owner: owner, stop: stop}
			var err error
			o.cursor, err = o.seed(setup)
			if err != nil {
				stop()
			}
			return o, err
		}}
	return b, headers, change
}

func TestLongWatchAnswersOnceOnAnAsksChange(t *testing.T) {
	b, headers, change := parkedWatchFixture()
	seen := parkedRevision("r1", gateway.WatchMetadata{})
	result := make(chan gateway.MessagesWatchResult, 1)
	go func() {
		out, _ := b.MessagesWatch(t.Context(), gateway.MessagesWatchInput{Revision: seen, WaitMs: maxWatchWaitMs})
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
	close(change)
	select {
	case out := <-result:
		if out.Outcome != wire.OutcomePage || out.AsksWake == "" || out.Revision == seen || out.Revision != parkedRevision("r1", out.WatchMetadata) {
			t.Fatal("the Asks change did not answer with a new revision", out)
		}
	case <-needs.Done():
		t.Fatal("the Asks change did not answer the long watch")
	}
	select {
	case <-headers.closed:
	case <-needs.Done():
		t.Fatal("the parked session stayed open after the answer")
	}
}

func TestLongWatchReleasesItsSessionOnCancel(t *testing.T) {
	b, headers, _ := parkedWatchFixture()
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
	b, _, _ := parkedWatchFixture()
	out, err := b.MessagesWatch(t.Context(), gateway.MessagesWatchInput{Revision: "r1", WaitMs: maxWatchWaitMs})
	if err != nil || out.Outcome != wire.OutcomePage || out.Revision != parkedRevision("r1", out.WatchMetadata) {
		t.Fatal("a stale revision did not answer the current page", out, err)
	}
}
