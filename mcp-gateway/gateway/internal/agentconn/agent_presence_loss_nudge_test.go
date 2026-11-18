package agentconn

import (
	"context"
	"io"
	"testing"
	"time"
)

// A helper that lost its admission retries at once for the first waiting
// request of the outage. Later requests start no attempt of their own: the
// retries follow the doubling backoff, so a chat whose admission cannot
// come back writes no retry line per request.
func TestAgentPresenceLossRetriesOnceForRequestsThenBacksOff(t *testing.T) {
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 64)}
	admission := newAgentToolAdmission()
	status := &messagesInboxStatus{admission: admission, recovery: f}
	attempts := make(chan struct{}, 64)
	waits := make(chan time.Duration, 64)
	timers := make(chan chan time.Time, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		superviseAgentPresence(ctx, func(context.Context, func(string), bool, func()) error {
			attempts <- struct{}{}
			return io.EOF
		}, status, func(d time.Duration) <-chan time.Time {
			timer := make(chan time.Time, 1)
			waits <- d
			timers <- timer
			return timer
		}, time.Now)
	}()
	t.Cleanup(func() { cancel(); <-done })
	attempt := func() {
		t.Helper()
		select {
		case <-attempts:
		case <-ctx.Done():
			t.Fatal("no attempt")
		}
	}
	waiting := func() (time.Duration, chan time.Time) {
		t.Helper()
		select {
		case d := <-waits:
			timer := <-timers
			select {
			case <-f.waits:
			case <-ctx.Done():
				t.Fatal("the presence did not wait for the runtime")
			}
			return d, timer
		case <-ctx.Done():
			t.Fatal("the presence did not wait")
		}
		return 0, nil
	}
	request := func() {
		t.Helper()
		admission.Await(ctx, time.Now())
	}
	attempt()
	first, _ := waiting()
	request()
	attempt()
	second, timer := waiting()
	if second <= first {
		t.Fatalf("the retry after a request's attempt waits %v, want more than %v", second, first)
	}
	request()
	request()
	select {
	case <-attempts:
		t.Fatal("a later request started an attempt of its own")
	default:
	}
	timer <- time.Time{}
	attempt()
	if third, _ := waiting(); third <= second {
		t.Fatalf("the backoff did not double: %v after %v", third, second)
	}
}
