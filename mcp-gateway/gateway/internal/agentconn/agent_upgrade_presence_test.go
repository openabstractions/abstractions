package agentconn

import (
	"context"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
	"io"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type upgradePresenceFixture struct {
	mu      sync.Mutex
	current uint64
	changed chan struct{}
	waits   chan uint64
}

func (f *upgradePresenceFixture) generation() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current
}

func (f *upgradePresenceFixture) publish(generation uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.current = generation
	close(f.changed)
	f.changed = make(chan struct{})
}

func (f *upgradePresenceFixture) waitNext(ctx context.Context, previous uint64) (uint64, error) {
	select {
	case f.waits <- previous:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	for {
		f.mu.Lock()
		current, changed := f.current, f.changed
		f.mu.Unlock()
		if current > previous {
			return current, nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
}

// Re-admission can run once for each verified replacement. The helper keeps
// its same local gate and refuses tools throughout the parked time.
func TestAgentPresenceWaitsForVerifiedRuntimeReplacement(t *testing.T) {
	for _, test := range []struct {
		name    string
		failure error
		confirm bool
	}{
		{"inbox", chatpresence.At(chatpresence.StepChatInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden}), true},
		{"announce", chatpresence.At(chatpresence.StepAnnounce, &chatpresence.AnnounceOutcomeError{Outcome: wire.ApplicationOutcomeForbidden}), true},
		{"runtime EOF", chatpresence.At(chatpresence.StepInboxOpen, io.EOF), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(testCaller(t))
			defer cancel()
			f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64)}
			admission := newAgentToolAdmission()
			status := &messagesInboxStatus{admission: admission, recovery: f}
			attempts := make(chan uint64)
			confirm := make(chan chan time.Time)
			admitted, done := make(chan struct{}), make(chan struct{})
			go func() {
				defer close(done)
				superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
					generation := f.generation()
					select {
					case attempts <- generation:
					case <-ctx.Done():
						return ctx.Err()
					}
					if generation < 3 {
						return test.failure
					}
					admission.Confirm(time.Now().Add(agentPresenceLease))
					ready("fresh-native-instance")
					close(admitted)
					<-ctx.Done()
					return ctx.Err()
				}, status, func(time.Duration) <-chan time.Time {
					tick := make(chan time.Time, 1)
					select {
					case confirm <- tick:
					case <-ctx.Done():
					}
					return tick
				}, time.Now)
			}()
			t.Cleanup(func() {
				cancel()
				<-done
			})
			next := func(events <-chan uint64, want uint64) {
				t.Helper()
				select {
				case got := <-events:
					if got != want {
						t.Fatalf("generation %d, want %d", got, want)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			next(attempts, 1)
			if test.confirm {
				select {
				case tick := <-confirm:
					tick <- time.Now()
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				next(attempts, 1)
			}
			// A plain runtime loss also arms the ordinary retry timer; it
			// stays unfired here, so only a verified generation wakes it.
			retry := func() {
				t.Helper()
				if test.confirm {
					return
				}
				select {
				case <-confirm:
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			retry()
			next(f.waits, 1)
			if _, closeCall, ok := admission.Begin(ctx); ok {
				closeCall()
				t.Fatal("parked admission accepted a tool")
			}
			f.publish(1) // A hint did not prove a different occurrence.
			f.publish(2)
			next(attempts, 2)
			retry()
			next(f.waits, 2) // No confirmation or presence timer in this generation.
			f.publish(3)
			next(attempts, 3)
			select {
			case <-admitted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if !admission.Current() || status.currentInstance() != "fresh-native-instance" {
				t.Fatal("fresh full admission did not reopen the gate")
			}
		})
	}
}

func TestAgentRuntimeRecoveryUsesFirstProofOnlyAsBaseline(t *testing.T) {
	ctx := testCaller(t)
	f := &upgradePresenceFixture{changed: make(chan struct{}), waits: make(chan uint64)}
	result := make(chan bool, 1)
	go func() { result <- waitAgentRuntimeReplacement(ctx, f, 0) }()
	check := func(want uint64) {
		t.Helper()
		select {
		case got := <-f.waits:
			if got != want {
				t.Fatalf("observed generation %d, want %d", got, want)
			}
		case <-result:
			t.Fatal("first runtime proof was treated as replacement")
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	check(0)
	f.publish(1)
	check(1)
	f.publish(2)
	select {
	case valid := <-result:
		if !valid {
			t.Fatal("verified generation did not resume admission")
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
