package agentconn

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

type parkClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *parkClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *parkClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// A request retries a parked admission once. Each refused retry makes later
// requests wait a doubling delay on the injected clock; a request inside the
// delay makes no attempt. A runtime replacement resets the delay. The park
// line names the step, the verdict and the runtime's reason.
func TestAgentPresenceParkedRequestsBackOffAndReplacementResets(t *testing.T) {
	var logged bytes.Buffer
	var logMu sync.Mutex
	log.SetOutput(&syncWriter{w: &logged, mu: &logMu})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	clock := &parkClock{at: time.Unix(1_000_000, 0)}
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 64)}
	admission := newAgentToolAdmission()
	status := &messagesInboxStatus{admission: admission, recovery: f}
	seen := make(chan bool, 16)
	parkRequestObserved = func(retry bool) { seen <- retry }
	t.Cleanup(func() { parkRequestObserved = nil })
	refusal := chatpresence.At(chatpresence.StepAnnounce, &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden, Reason: "rights"})
	attempts := make(chan int, 64)
	count := 0
	done := make(chan struct{})
	go func() {
		defer close(done)
		superviseAgentPresence(ctx, func(ctx context.Context, _ func(string), _ bool, _ func()) error {
			count++
			attempts <- count
			return refusal
		}, status, readmitImmediately, clock.now)
	}()
	t.Cleanup(func() { cancel(); <-done })
	attempt := func(want int) {
		t.Helper()
		select {
		case got := <-attempts:
			if got != want {
				t.Fatalf("attempt %d, want %d", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("no attempt %d", want)
		}
	}
	parked := func() {
		t.Helper()
		select {
		case <-f.waits:
		case <-ctx.Done():
			t.Fatal("the presence did not park")
		}
	}
	request := func(wantRetry bool) {
		t.Helper()
		admission.Await(ctx, clock.now())
		select {
		case retry := <-seen:
			if retry != wantRetry {
				t.Fatalf("request retried %t, want %t", retry, wantRetry)
			}
		case <-ctx.Done():
			t.Fatal("the parked presence did not read the request")
		}
	}
	noAttempt := func() {
		t.Helper()
		select {
		case got := <-attempts:
			t.Fatalf("attempt %d without a retry", got)
		default:
		}
	}
	attempt(1)
	attempt(2)
	parked()
	request(true)
	attempt(3)
	parked()
	// The refused retry sets a one-delay wait; the read request above
	// returned without an attempt, so none can follow it.
	request(false)
	noAttempt()
	clock.advance(agentReadmitFirstDelay)
	request(true)
	attempt(4)
	parked()
	// The delay doubled.
	clock.advance(agentReadmitFirstDelay)
	request(false)
	noAttempt()
	clock.advance(agentReadmitFirstDelay)
	request(true)
	attempt(5)
	parked()
	// A runtime replacement retries and resets the delay to one step.
	f.publish(2)
	attempt(6)
	parked()
	request(false)
	noAttempt()
	clock.advance(agentReadmitFirstDelay)
	request(true)
	attempt(7)
	parked()
	logMu.Lock()
	text := logged.String()
	logMu.Unlock()
	if !strings.Contains(text, "parked after a confirmed refusal at announce: announce_forbidden reason=\"rights\"") {
		t.Fatalf("park line %q", text)
	}
}

// A completed registration ends a parked wait at once, whatever the delay.
func TestAgentPresenceParkedWaitEndsOnRegistration(t *testing.T) {
	ctx := testCaller(t)
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 4)}
	registered := make(chan struct{})
	close(registered)
	clock := &parkClock{at: time.Unix(1_000_000, 0)}
	if wake := waitAgentRuntimeParked(ctx, f, 1, nil, registered, clock.now().Add(time.Hour), clock.now); wake != parkWakeRegistered {
		t.Fatalf("wake %d, want registered", wake)
	}
}

type syncWriter struct {
	w  *bytes.Buffer
	mu *sync.Mutex
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
