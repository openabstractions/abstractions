package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/listen"
)

// abandonFixture drives one session against a scripted application that
// reads every frame the session writes.
type abandonFixture struct {
	t      *testing.T
	s      *ownedApplicationSession
	server interface{ Write([]byte) (int, error) }
	base   context.Context
	frames chan map[string]json.RawMessage
	// written receives once each request's write returned.
	written chan struct{}
}

func newAbandonFixture(t *testing.T) *abandonFixture {
	s, server := ownedSessionFixture(t, nil)
	r := ownedFixtureInitialize(t, s, server, "2025-11-25")
	base, stop := testWaitContext(t, t.Context())
	t.Cleanup(func() { stop(); s.Close() })
	f := &abandonFixture{t: t, s: s, server: server, base: base, frames: make(chan map[string]json.RawMessage, 64), written: make(chan struct{}, 64)}
	s.written = func() {
		select {
		case f.written <- struct{}{}:
		default:
		}
	}
	go func() {
		defer close(f.frames)
		for {
			line, err := listen.ReadFrameFrom(r, ownedApplicationFrameLimit)
			if err != nil {
				return
			}
			var frame map[string]json.RawMessage
			if json.Unmarshal(line, &frame) != nil {
				return
			}
			f.frames <- frame
		}
	}()
	return f
}

// request returns the next request frame, skipping cancel notices.
func (f *abandonFixture) request() map[string]json.RawMessage {
	f.t.Helper()
	for {
		select {
		case frame, ok := <-f.frames:
			if !ok {
				f.t.Fatal("the session stopped writing")
			}
			if len(frame["id"]) != 0 {
				return frame
			}
		case <-f.base.Done():
			f.t.Fatal("no request came")
		}
	}
}

func (f *abandonFixture) answer(id json.RawMessage, job string) {
	f.t.Helper()
	result, err := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeAccepted, Job: job, Effects: "{}"})
	if err != nil {
		f.t.Fatal(err)
	}
	ownedFixtureReply(f.server, id, map[string]any{"structuredContent": json.RawMessage(result)})
}

func (f *abandonFixture) call(ctx context.Context) <-chan string {
	done := make(chan string, 1)
	go func() {
		out, err := f.s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
		if err != nil {
			done <- "error: " + err.Error()
			return
		}
		done <- string(out)
	}()
	return done
}

// abandonOne writes one call and cancels its caller once the request
// arrived, as a person closing a window does.
func (f *abandonFixture) abandonOne() json.RawMessage {
	f.t.Helper()
	ctx, leave := context.WithCancel(f.base)
	for len(f.written) > 0 {
		<-f.written
	}
	done := f.call(ctx)
	sent := f.request()
	select {
	case <-f.written:
	case <-f.base.Done():
		f.t.Fatal("the write never returned")
	}
	leave()
	if got := <-done; !strings.Contains(got, errOwnedApplicationAbandoned.Error()) {
		f.t.Fatal("the caller was not abandoned:", got)
	}
	return sent["id"]
}

func (f *abandonFixture) open() bool {
	select {
	case <-f.s.done:
		return false
	default:
		return true
	}
}

// ownedExpiredContext reports its time limit as passed once expire runs.
type ownedExpiredContext struct {
	context.Context
	done chan struct{}
	once sync.Once
}

func (c *ownedExpiredContext) Done() <-chan struct{} { return c.done }
func (c *ownedExpiredContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}
func (c *ownedExpiredContext) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *ownedExpiredContext) expire()                     { c.once.Do(func() { close(c.done) }) }

// Ten calls cancelled one after another to an application that stays
// silent about them, as the newest protocol asks, and answers every other call keep
// the session.
func TestOwnedApplicationSessionManyCancelledCallsKeepSession(t *testing.T) {
	f := newAbandonFixture(t)
	for range 10 {
		f.abandonOne()
	}
	done := f.call(f.base)
	f.answer(f.request()["id"], "after-ten")
	if got := <-done; !strings.Contains(got, "after-ten") {
		t.Fatal("the call after ten cancelled calls got", got)
	}
	for range 10 {
		f.abandonOne()
		done := f.call(f.base)
		f.answer(f.request()["id"], "between")
		if got := <-done; !strings.Contains(got, "between") {
			t.Fatal("a call between cancelled ones got", got)
		}
	}
	if !f.open() {
		t.Fatal("the session retired")
	}
}

// A late answer to a cancelled call, sent after a later call was answered,
// is dropped and reaches no caller.
func TestOwnedApplicationSessionLateAnswerAfterAnsweredCallIsDropped(t *testing.T) {
	f := newAbandonFixture(t)
	first := f.abandonOne()
	done := f.call(f.base)
	f.answer(f.request()["id"], "second")
	if got := <-done; !strings.Contains(got, "second") {
		t.Fatal("the second call got", got)
	}
	f.answer(first, "late")
	done = f.call(f.base)
	f.answer(f.request()["id"], "third")
	if got := <-done; !strings.Contains(got, "third") {
		t.Fatal("the third call got", got)
	}
	if !f.open() || f.s.abandonedCount() != 0 {
		t.Fatalf("open %t, counted %d", f.open(), f.s.abandonedCount())
	}
}

// An application that answers nothing any more is retired once a later
// caller's whole wait passes; a caller that only cancels leaves it open.
func TestOwnedApplicationSessionSilentApplicationRetires(t *testing.T) {
	f := newAbandonFixture(t)
	f.abandonOne()
	f.abandonOne()
	f.abandonOne()
	if !f.open() {
		t.Fatal("cancelled callers retired the session")
	}
	ctx := &ownedExpiredContext{Context: f.base, done: make(chan struct{})}
	done := f.call(ctx)
	f.request()
	ctx.expire()
	got := <-done
	if f.open() {
		t.Fatal("a silent application kept its session:", got)
	}
}

// An application that declares four calls in flight is retired once more
// than four cancelled calls and one whole wait stay unanswered.
func TestOwnedApplicationSessionDeclaredCallsInFlightAreTheRoom(t *testing.T) {
	f := newAbandonFixture(t)
	f.s.abandonedRoom.Store(4)
	wholeWait := func() string {
		ctx := &ownedExpiredContext{Context: f.base, done: make(chan struct{})}
		for len(f.written) > 0 {
			<-f.written
		}
		done := f.call(ctx)
		f.request()
		<-f.written
		ctx.expire()
		return <-done
	}
	for range 4 {
		f.abandonOne()
	}
	if got := wholeWait(); !f.open() {
		t.Fatal("four unanswered calls retired the session:", got)
	}
	if got := wholeWait(); f.open() {
		t.Fatal("a silent application kept its session:", got)
	}
}

// An answer the reader took before its caller's cancel was recorded is
// dropped; the next caller's command is sent and answered.
func TestOwnedApplicationSessionAnswerRacingItsCancelIsDropped(t *testing.T) {
	f := newAbandonFixture(t)
	// The answer and the cancel both arrive before the write reports back.
	var race atomic.Pointer[context.CancelFunc]
	f.s.written = func() {
		if leave := race.Swap(nil); leave != nil {
			f.answer(f.request()["id"], "raced")
			(*leave)()
		}
	}
	abandoned := 0
	for range 40 {
		ctx, leave := context.WithCancel(f.base)
		race.Store(&leave)
		if got := <-f.call(ctx); strings.Contains(got, errOwnedApplicationAbandoned.Error()) {
			abandoned++
		}
		leave()
		next := f.call(f.base)
		go func() { f.answer(f.request()["id"], "next") }()
		if got := <-next; !strings.Contains(got, "next") {
			t.Fatalf("after %d cancels that raced their answers the next caller got %s", abandoned, got)
		}
	}
	if abandoned == 0 {
		t.Fatal("no cancel raced its answer in 40 calls")
	}
}
