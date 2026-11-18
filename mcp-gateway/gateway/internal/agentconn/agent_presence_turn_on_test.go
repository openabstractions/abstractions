package agentconn

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	chatpresence "github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/presence"
)

// turnOnTimers fires every delay the supervisor waits on at once, except the
// retry timer of a chat parked because its app is not turned on: that one
// goes to the test.
type turnOnTimers struct {
	mu     sync.Mutex
	next   bool
	parked chan turnOnTimer
}

type turnOnTimer struct {
	d    time.Duration
	fire chan time.Time
}

func (p *turnOnTimers) observe(d time.Duration) {
	p.mu.Lock()
	p.next = true
	p.mu.Unlock()
}

func (p *turnOnTimers) after(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	p.mu.Lock()
	turnOn := p.next
	p.next = false
	p.mu.Unlock()
	if turnOn {
		p.parked <- turnOnTimer{d: d, fire: ch}
	} else {
		ch <- time.Time{}
	}
	return ch
}

// startParkedChat runs a chat's presence whose inbox open the runtime refuses
// with reason until open is set; then it is admitted.
func startParkedChat(t *testing.T, reason string, open *atomic.Bool) (context.Context, *turnOnTimers, chan int, chan struct{}, *agentToolAdmission) {
	t.Helper()
	ctx, cancel := context.WithCancel(testCaller(t))
	f := &upgradePresenceFixture{current: 1, changed: make(chan struct{}), waits: make(chan uint64, 1024)}
	admission := newAgentToolAdmission()
	status := &messagesInboxStatus{admission: admission, recovery: f}
	timers := &turnOnTimers{parked: make(chan turnOnTimer, 16)}
	parkTurnOnObserved = timers.observe
	t.Cleanup(func() { parkTurnOnObserved = nil })
	attempts, admitted := make(chan int, 1024), make(chan struct{}, 4)
	refusal := chatpresence.At(chatpresence.StepInboxOpen, &chatpresence.InboxOutcomeError{Outcome: messages.OutcomeForbidden, Reason: reason})
	done := make(chan struct{})
	count := 0
	go func() {
		defer close(done)
		superviseAgentPresence(ctx, func(ctx context.Context, ok func(string), _ bool, _ func()) error {
			count++
			attempts <- count
			if !open.Load() {
				return refusal
			}
			ok("instance")
			admitted <- struct{}{}
			<-ctx.Done()
			return ctx.Err()
		}, status, timers.after, time.Now)
	}()
	t.Cleanup(func() { cancel(); <-done })
	return ctx, timers, attempts, admitted, admission
}

// A chat open while its app is not turned on admits again by itself after
// Turn on, with no tool call. Its retries wait 1 s, then double up to the cap.
func TestAgentPresenceNotTurnedOnAdmitsAgainWithoutRequest(t *testing.T) {
	var open atomic.Bool
	ctx, timers, _, admitted, _ := startParkedChat(t, appNotTurnedOnReason, &open)
	next := func() turnOnTimer {
		t.Helper()
		select {
		case tm := <-timers.parked:
			return tm
		case <-ctx.Done():
			t.Fatal("a chat parked because its app is not turned on waits for no timer")
		}
		return turnOnTimer{}
	}
	var delays []time.Duration
	timer := next()
	for range 5 {
		delays = append(delays, timer.d)
		timer.fire <- time.Now()
		timer = next()
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, agentTurnOnMaxDelay}
	for i := range want {
		if delays[i] != want[i] {
			t.Fatalf("retry delays %v, want %v", delays, want)
		}
	}
	open.Store(true)
	timer.fire <- time.Now()
	select {
	case <-admitted:
	case <-ctx.Done():
		t.Fatal("the chat was not admitted again after Turn on")
	}
}

// A chat refused for another reason, as for a removed or blocked app, stays
// parked: no timer retries it, and a request still retries it once.
func TestAgentPresenceOtherRefusalStaysParked(t *testing.T) {
	for _, reason := range []string{"rights", "app:removed", ""} {
		t.Run(reason, func(t *testing.T) {
			seen := make(chan bool, 16)
			parkRequestObserved = func(retry bool) { seen <- retry }
			t.Cleanup(func() { parkRequestObserved = nil })
			var open atomic.Bool
			ctx, timers, _, _, admission := startParkedChat(t, reason, &open)
			// A request reaches the parked wait only once the chat has parked;
			// one made earlier is answered without it.
		park:
			for {
				admission.Await(ctx, time.Now())
				select {
				case <-seen:
					break park
				case <-ctx.Done():
					t.Fatal("the chat did not park")
				default:
					runtime.Gosched()
				}
			}
			select {
			case tm := <-timers.parked:
				t.Fatalf("a chat refused with reason %q retries on a %v timer", reason, tm.d)
			default:
			}
		})
	}
}
