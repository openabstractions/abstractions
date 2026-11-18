package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	"github.com/openabstractions/abstraction-identity/listen"
)

type sideFixture struct {
	t      *testing.T
	s      *ownedApplicationSession
	frames chan map[string]json.RawMessage
	reply  func(id json.RawMessage, text string)
	write  func(frame []byte)
}

func newSideFixture(t *testing.T) *sideFixture {
	t.Helper()
	s, server := ownedSessionFixture(t, nil)
	r := ownedFixtureInitialize(t, s, server, "2025-11-25")
	f := &sideFixture{t: t, s: s, frames: make(chan map[string]json.RawMessage, 16)}
	go func() {
		for {
			request := ownedFixtureRequest(t, r)
			if request == nil {
				close(f.frames)
				return
			}
			f.frames <- request
		}
	}()
	f.write = func(frame []byte) { _ = listen.WriteFrameTo(server, frame, ownedApplicationFrameLimit) }
	f.reply = func(id json.RawMessage, text string) {
		ownedFixtureReply(server, id, map[string]any{"structuredContent": json.RawMessage(text)})
	}
	return f
}

// next is the next frame the application received.
func (f *sideFixture) next() map[string]json.RawMessage {
	f.t.Helper()
	select {
	case frame, ok := <-f.frames:
		if !ok {
			f.t.Fatal("the session ended")
		}
		return frame
	case <-testWait(f.t):
		f.t.Fatal("no frame")
		return nil
	}
}

type sideAnswer struct {
	text []byte
	err  error
}

func (f *sideFixture) side(ctx context.Context, pointer string) chan sideAnswer {
	answer := make(chan sideAnswer, 1)
	go func() {
		text, err := f.s.sideCall(ctx, "wake_end", []byte(`{"context":"c","pointer":"`+pointer+`"}`), func(context.Context) error { return nil })
		answer <- sideAnswer{text, err}
	}()
	return answer
}

func awaitSide(t *testing.T, answer chan sideAnswer) sideAnswer {
	t.Helper()
	select {
	case a := <-answer:
		return a
	case <-testWait(t):
		t.Fatal("no side answer")
		return sideAnswer{}
	}
}

const sideApplied = `{"outcome":"applied","reason":""}`

// Two side calls wait while an ordinary call is sent and answered; the
// application answers them in reverse order, and each gets its own answer.
func TestSideCallsWaitBesideOrdinaryCalls(t *testing.T) {
	f := newSideFixture(t)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	first := f.side(ctx, "p1")
	firstFrame := f.next()
	second := f.side(ctx, "p2")
	secondFrame := f.next()
	ordinary := make(chan error, 1)
	go func() {
		_, err := f.s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
		ordinary <- err
	}()
	call := f.next()
	canonical, _ := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1"})
	f.reply(call["id"], string(canonical))
	select {
	case err := <-ordinary:
		if err != nil {
			t.Fatalf("the ordinary call beside two waiting side calls: %v", err)
		}
	case <-testWait(t):
		t.Fatal("the ordinary call waited for the side calls")
	}
	f.reply(secondFrame["id"], `{"outcome":"unavailable","reason":"ended:exit"}`)
	f.reply(firstFrame["id"], sideApplied)
	if a := awaitSide(t, second); a.err != nil || string(a.text) != `{"outcome":"unavailable","reason":"ended:exit"}` {
		t.Fatalf("second: %s %v", a.text, a.err)
	}
	if a := awaitSide(t, first); a.err != nil || string(a.text) != sideApplied {
		t.Fatalf("first: %s %v", a.text, a.err)
	}
}

// A cancelled side call sends notifications/cancelled for its id; its late
// answer is dropped and never reaches the next ordinary call.
func TestSideCallCancelDropsTheLateAnswer(t *testing.T) {
	f := newSideFixture(t)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	sideCtx, stop := context.WithCancel(ctx)
	waiting := f.side(sideCtx, "p1")
	frame := f.next()
	stop()
	if a := awaitSide(t, waiting); !errors.Is(a.err, context.Canceled) {
		t.Fatalf("the cancelled side call: %s %v", a.text, a.err)
	}
	note := f.next()
	var params struct {
		RequestID json.RawMessage `json:"requestId"`
	}
	_ = json.Unmarshal(note["params"], &params)
	if string(note["method"]) != `"notifications/cancelled"` || string(params.RequestID) != string(frame["id"]) {
		t.Fatalf("the cancel: %v", note)
	}
	f.reply(frame["id"], sideApplied)
	ordinary := make(chan error, 1)
	go func() {
		_, err := f.s.call(ctx, ownedFixtureCall(), ownedFixtureResult, ownedFixtureAuthorize)
		ordinary <- err
	}()
	call := f.next()
	canonical, _ := appmodel.ToJSON(&appmodel.CommandResult{Outcome: appmodel.CommandOutcomeApplied, Revision: "r1"})
	f.reply(call["id"], string(canonical))
	if err := <-ordinary; err != nil {
		t.Fatalf("the ordinary call after a late side answer: %v", err)
	}
	select {
	case <-f.s.done:
		t.Fatal("a late side answer ended the session")
	default:
	}
}

// A session that ends answers every waiting side call with an error.
func TestSessionEndAnswersWaitingSideCalls(t *testing.T) {
	f := newSideFixture(t)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	first, second := f.side(ctx, "p1"), f.side(ctx, "p2")
	f.next()
	f.next()
	f.s.Close()
	for _, answer := range []chan sideAnswer{first, second} {
		if a := awaitSide(t, answer); a.err == nil {
			t.Fatalf("a side call answered after the session ended: %s", a.text)
		}
	}
}

// A request frame from the application that carries a side call's id is
// dropped, and the side call keeps waiting for its answer.
func TestSideCallKeepsWaitingPastARequestWithItsID(t *testing.T) {
	f := newSideFixture(t)
	ctx, cancel := testWaitContext(t, context.Background())
	defer cancel()
	waiting := f.side(ctx, "p1")
	frame := f.next()
	request, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": frame["id"], "method": "tools/call", "params": map[string]any{}})
	f.write(request)
	f.reply(frame["id"], sideApplied)
	if a := awaitSide(t, waiting); a.err != nil || string(a.text) != sideApplied {
		t.Fatalf("the side call after a request with its id: %s %v", a.text, a.err)
	}
}
