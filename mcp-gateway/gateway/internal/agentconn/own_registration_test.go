package agentconn

import (
	"context"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// superviseHeld runs one presence whose inbox the runtime refuses until
// admit is true, with this process's registration held for its name. It
// reports each attempt's number on attempts.
func superviseHeld(t *testing.T, admit func(int) bool) (*messagesInboxStatus, <-chan int, func(bool), context.CancelFunc) {
	t.Helper()
	status := &messagesInboxStatus{admission: newAgentToolAdmission()}
	attempts := make(chan int, 16)
	done := OwnRegistrationPending()
	ctx, cancel := context.WithCancel(testCaller(t))
	n := 0
	go superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
		n++
		attempts <- n
		if admit(n) {
			ready("registered")
			until, _ := ctx.Deadline()
			status.admission.Confirm(until)
			<-ctx.Done()
			return ctx.Err()
		}
		return chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden})
	}, status, readmitImmediately, time.Now)
	return status, attempts, done, cancel
}

func nextAttempt(t *testing.T, attempts <-chan int) int {
	t.Helper()
	select {
	case n := <-attempts:
		return n
	case <-t.Context().Done():
		t.Fatal("no further attempt")
	}
	return 0
}

// A confirmed inbox refusal while the registration is held waits for it;
// its completion re-admits exactly once.
func TestPresenceReadmitsOnceWhenTheHeldRegistrationCompletes(t *testing.T) {
	registered := make(chan struct{})
	status, attempts, done, cancel := superviseHeld(t, func(n int) bool {
		select {
		case <-registered:
			return true
		default:
			return false
		}
	})
	defer cancel()
	nextAttempt(t, attempts)
	nextAttempt(t, attempts)
	select {
	case n := <-attempts:
		t.Fatalf("attempt %d before the registration completed", n)
	default:
	}
	close(registered)
	done(true)
	if n := nextAttempt(t, attempts); n != 3 {
		t.Fatalf("re-admit was attempt %d", n)
	}
	if status.admission.Snapshot().Final {
		t.Fatal("the re-admitted presence is parked")
	}
}

// When the re-admit is refused too, the refusal is final as before: one
// re-admit, one confirmation, then the presence parks.
func TestPresenceParksWhenTheReadmitIsRefused(t *testing.T) {
	status, attempts, done, cancel := superviseHeld(t, func(int) bool { return false })
	defer cancel()
	nextAttempt(t, attempts)
	nextAttempt(t, attempts)
	done(true)
	nextAttempt(t, attempts)
	nextAttempt(t, attempts)
	for !status.admission.Snapshot().Final {
		select {
		case n := <-attempts:
			t.Fatalf("attempt %d after the confirmed refusal", n)
		case <-t.Context().Done():
			t.Fatal("the presence did not park")
		default:
		}
	}
	if status.admission.Snapshot().Final != true {
		t.Fatal("not parked")
	}
}

// A registration that completes after the first refusal and before the
// confirming one still re-admits once.
func TestPresenceReadmitsWhenTheRegistrationCompletesBeforeTheConfirm(t *testing.T) {
	var done func(bool)
	ready := make(chan struct{})
	registered := make(chan struct{})
	status, attempts, held, cancel := superviseHeld(t, func(n int) bool {
		if n == 2 {
			<-ready
			done(true)
			close(registered)
		}
		return n >= 3
	})
	defer cancel()
	done = held
	close(ready)
	nextAttempt(t, attempts)
	nextAttempt(t, attempts)
	<-registered
	if n := nextAttempt(t, attempts); n != 3 {
		t.Fatalf("re-admit was attempt %d", n)
	}
	if status.admission.Snapshot().Final {
		t.Fatal("the re-admitted presence is parked")
	}
}

// With a runtime readiness source, a refused re-admit after the
// registration parks the presence. The session start that waits on it
// admits again, and the helper binds within the caller's deadline.
func TestPresenceRefusedReadmitAfterRegistrationEndsOnTheNextRequest(t *testing.T) {
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 16)}
	status := &messagesInboxStatus{admission: newAgentToolAdmission(), recovery: f}
	attempts := make(chan int, 16)
	done := OwnRegistrationPending()
	defer done(false)
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	n := 0
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
			n++
			attempts <- n
			if n >= 5 {
				ready("registered")
				status.admission.Confirm(time.Now().Add(agentPresenceLease))
				<-ctx.Done()
				return ctx.Err()
			}
			return chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden})
		}, status, readmitImmediately, time.Now)
	}()
	defer func() { cancel(); <-stopped }()
	nextAttempt(t, attempts)
	nextAttempt(t, attempts)
	done(true)
	nextAttempt(t, attempts)
	nextAttempt(t, attempts)
	select {
	case <-f.waits:
	case <-ctx.Done():
		t.Fatal("the refused re-admit did not park")
	}
	if state := status.admission.Snapshot(); state.Final || !state.Parked {
		t.Fatalf("admission %+v, want parked and not final", state)
	}
	if !status.admission.Hold(ctx) {
		t.Fatalf("admission %+v, want admitted", status.admission.Snapshot())
	}
	if got := nextAttempt(t, attempts); got != 5 {
		t.Fatalf("admitted at attempt %d, want 5", got)
	}
}
