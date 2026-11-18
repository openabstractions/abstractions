package agentconn

import (
	"context"
	"testing"
	"time"

	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A confirmed ambiguous refusal parks the helper. With no runtime
// replacement, the caller's next request retries the full admission once;
// a refused retry parks again and makes no further attempt by itself.
func TestAgentPresenceParkedRefusalRetriesOnTheNextRequest(t *testing.T) {
	for _, test := range []struct {
		name    string
		request func(context.Context, *agentToolAdmission, time.Time) bool
	}{
		// A native tool call waits with Await; an unbound Claude session
		// start holds with Hold.
		{"tool call", func(ctx context.Context, a *agentToolAdmission, until time.Time) bool { return a.Await(ctx, until) }},
		{"session start", func(ctx context.Context, a *agentToolAdmission, _ time.Time) bool { return a.Hold(ctx) }},
	} {
		t.Run(test.name, func(t *testing.T) { parkedRefusalRetries(t, test.request) })
	}
}

func parkedRefusalRetries(t *testing.T, request func(context.Context, *agentToolAdmission, time.Time) bool) {
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 16)}
	admission := newAgentToolAdmission()
	status := &messagesInboxStatus{admission: admission, recovery: f}
	refusal := chatpresence.At(chatpresence.StepChatInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden})
	attempts := make(chan int)
	done := make(chan struct{})
	count := 0
	go func() {
		defer close(done)
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
			count++
			select {
			case attempts <- count:
			case <-ctx.Done():
				return ctx.Err()
			}
			if count <= 3 {
				return refusal
			}
			admission.Confirm(time.Now().Add(agentPresenceLease))
			ready("native-instance")
			<-ctx.Done()
			return ctx.Err()
		}, status, func(time.Duration) <-chan time.Time {
			tick := make(chan time.Time, 1)
			tick <- time.Now()
			return tick
		}, time.Now)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	for want := 1; want <= 2; want++ {
		select {
		case got := <-attempts:
			if got != want {
				t.Fatalf("attempt %d, want %d", got, want)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	// The helper parks: it waits for a runtime replacement that never comes.
	select {
	case <-f.waits:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if state := admission.Snapshot(); !state.Parked || state.Final {
		t.Fatalf("admission %+v, want parked and not final", state)
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(agentPresenceLease)
	}
	called := make(chan bool, 1)
	requestCtx, endRequest := context.WithCancel(ctx)
	defer endRequest()
	go func() { called <- request(requestCtx, admission, deadline) }()
	select {
	case got := <-attempts:
		if got != 3 {
			t.Fatalf("attempt %d, want 3", got)
		}
	case <-ctx.Done():
		t.Fatal("the parked helper did not retry on the caller's request")
	}
	// The refused retry parks again and waits for the next request.
	select {
	case <-f.waits:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case got := <-attempts:
		t.Fatalf("attempt %d without a request", got)
	default:
	}
	if state := admission.Snapshot(); !state.Parked || state.Final {
		t.Fatalf("admission %+v, want parked and not final", state)
	}
	endRequest()
	if <-called {
		t.Fatal("the request was admitted after a refused retry")
	}
}
