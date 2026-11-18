package agentconn

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// With OA stopped, every retry runs the full native attempt, the retry delay
// grows to agentRuntimeAbsentMaxDelay and stays there, and a runtime start
// wakes the helper before its timer.
func TestAgentPresenceRetriesSparselyWhileTheRuntimeIsAbsent(t *testing.T) {
	ctx, cancel := context.WithCancel(testCaller(t))
	defer cancel()
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 256)}
	admission := newAgentToolAdmission()
	status := &messagesInboxStatus{admission: admission, recovery: f}
	attempts := make(chan uint64)
	type timer struct {
		delay time.Duration
		fire  chan time.Time
	}
	timers := make(chan timer)
	admitted, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		first := true
		superviseAgentPresence(ctx, func(ctx context.Context, ready func(string), _ bool, _ func()) error {
			generation := f.generation()
			select {
			case attempts <- generation:
			case <-ctx.Done():
				return ctx.Err()
			}
			if first {
				first = false
				return chatpresence.At(chatpresence.StepInboxOpen, io.EOF)
			}
			if generation < 2 {
				return chatpresence.At(chatpresence.StepResolve, errors.New("the runtime's pipe is absent"))
			}
			admission.Confirm(time.Now().Add(agentPresenceLease))
			ready("fresh-native-instance")
			close(admitted)
			<-ctx.Done()
			return ctx.Err()
		}, status, func(d time.Duration) <-chan time.Time {
			fire := make(chan time.Time, 1)
			select {
			case timers <- timer{d, fire}:
			case <-ctx.Done():
			}
			return fire
		}, time.Now)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	receive := func() timer {
		t.Helper()
		select {
		case <-attempts:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case got := <-timers:
			return got
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return timer{}
	}
	var last time.Duration
	for range 16 {
		got := receive()
		if got.delay < last || got.delay > agentRuntimeAbsentMaxDelay {
			t.Fatalf("retry delay %v after %v, cap %v", got.delay, last, agentRuntimeAbsentMaxDelay)
		}
		last = got.delay
		got.fire <- time.Now()
	}
	if last != agentRuntimeAbsentMaxDelay {
		t.Fatalf("the retry delay settled at %v, want %v", last, agentRuntimeAbsentMaxDelay)
	}
	// The runtime starts: its readiness wakes the waiting helper before the
	// timer fires, and the next attempt admits.
	got := receive()
	if got.delay != agentRuntimeAbsentMaxDelay {
		t.Fatalf("retry delay %v", got.delay)
	}
	f.publish(2)
	select {
	case generation := <-attempts:
		if generation != 2 {
			t.Fatalf("attempt at generation %d", generation)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-admitted:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
