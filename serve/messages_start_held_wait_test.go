package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A message for a receiver whose earlier start is kept with an unknown
// outcome waits for that attempt's expiry: it counts no try and gets no
// woken gap. This holds for another chat of the receiver and for the same
// closed chat.
// The second question's stored lifetimes. They are record fields that
// outlast the test; nothing waits on them.
const (
	heldTestMessageLife  = time.Hour
	heldTestAnswerWindow = time.Minute
)

func TestMessagesStartHeldAttemptIsAWait(t *testing.T) {
	for _, same := range []bool{false, true} {
		name := "other chat"
		if same {
			name = "same chat"
		}
		t.Run(name, func(t *testing.T) {
			h, key, r, calls, _ := chatStartFixture(t)
			allowMessageStartFixture(t, h, key, r)
			contextName := chatFixtureContext(t, r)
			if !same {
				other, err := h.messages.contextForChat(context.Background(), h.directory.owner, r.Receiver, "22222222-2222-4222-8222-222222222222", retainedChatOf(t, "22222222-2222-4222-8222-222222222222"))
				if err != nil {
					t.Fatal(err)
				}
				contextName = other
			}
			if err := h.progressMessageStartSettled(context.Background(), key, r); err != nil || calls.Load() != 1 {
				t.Fatal("first start", err, calls.Load())
			}
			if !h.directory.lock(context.Background()) {
				t.Fatal("lock")
			}
			held := h.directory.attempts["receiver"]
			h.directory.unlock()
			if held == nil || !held.completed || held.expires.IsZero() {
				t.Fatal("the first start is not kept with an unknown outcome", held)
			}
			request := msg.SendRequest{To: "app:receiver", Context: contextName, Kind: msg.KindQuestion, Subject: "s", Body: "b", IdempotencyKey: "second", ExpiresUnixMs: time.Now().Add(heldTestMessageLife).UnixMilli(), AnswerByUnixMs: time.Now().Add(heldTestAnswerWindow).UnixMilli()}
			if got := h.messages.accept(context.Background(), r.Actor, r.Receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			secondKey := h.messages.key(r.Actor, "second")
			second, err := h.messages.readRecord(context.Background(), secondKey)
			if err != nil || second == nil {
				t.Fatal(err)
			}
			if err := h.progressMessageStartSettled(context.Background(), secondKey, second); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatal("the receiver started twice", calls.Load())
			}
			stored, err := h.messages.readRecord(context.Background(), secondKey)
			if err != nil || stored == nil {
				t.Fatal(stored, err)
			}
			if stored.Start == nil {
				t.Fatal("the second message has no start")
			}
			if stored.Start.Tries != 0 {
				t.Fatal("a held start counted a try", stored.Start.Tries)
			}
			if again := stored.Start.Again - held.expires.UnixMilli(); stored.Start.State != "unknown" || again < -1 || again > 1 {
				t.Fatal("the held start does not wait for the kept attempt's expiry", stored.Start.State, stored.Start.Reason, stored.Start.Again, held.expires.UnixMilli())
			}
		})
	}
}

// A message that meets a start of its receiver still in flight waits for
// that start to end and is decided by its outcome: here the kept attempt's
// expiry, read after the launch was released.
func TestMessagesStartWaitsForAStartInFlight(t *testing.T) {
	h, key, r, calls, _ := chatStartFixture(t)
	allowMessageStartFixture(t, h, key, r)
	other, err := h.messages.contextForChat(context.Background(), h.directory.owner, r.Receiver, "22222222-2222-4222-8222-222222222222", retainedChatOf(t, "22222222-2222-4222-8222-222222222222"))
	if err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	var once atomic.Bool
	launch := h.directory.launchMessageStart
	h.directory.launchMessageStart = func(ctx context.Context, req applicationMessageStartRequest, check func(context.Context) error) error {
		if once.CompareAndSwap(false, true) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return launch(ctx, req, check)
	}
	if err := h.progressMessageStart(context.Background(), key, r); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-testWait(t):
		t.Fatal("the first start never launched")
	}
	request := msg.SendRequest{To: "app:receiver", Context: other, Kind: msg.KindQuestion, Subject: "s", Body: "b", IdempotencyKey: "second", ExpiresUnixMs: time.Now().Add(heldTestMessageLife).UnixMilli(), AnswerByUnixMs: time.Now().Add(heldTestAnswerWindow).UnixMilli()}
	if got := h.messages.accept(context.Background(), r.Actor, r.Receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	secondKey := h.messages.key(r.Actor, "second")
	second, err := h.messages.readRecord(context.Background(), secondKey)
	if err != nil || second == nil {
		t.Fatal(err)
	}
	// The messages clock lies an hour behind the directory's: a refusal
	// without the attempt's expiry would be due an hour before it.
	behind := time.Now().Add(-time.Hour)
	h.messages.now = func() time.Time { return behind }
	waiting := make(chan struct{})
	h.directory.messageStartHeldWait = func() { close(waiting) }
	if err := h.progressMessageStart(context.Background(), secondKey, second); err != nil {
		t.Fatal(err)
	}
	select {
	case <-waiting:
	case <-testWait(t):
		t.Fatal("the second start did not wait for the first")
	}
	close(release)
	h.messageStarts.wait()
	if calls.Load() != 1 {
		t.Fatal("the receiver started twice", calls.Load())
	}
	if !h.directory.lock(context.Background()) {
		t.Fatal("lock")
	}
	held := h.directory.attempts["receiver"]
	h.directory.unlock()
	if held == nil || !held.completed {
		t.Fatal("the first start is not kept", held)
	}
	stored, err := h.messages.readRecord(context.Background(), secondKey)
	if err != nil || stored == nil || stored.Start == nil {
		t.Fatal(stored, err)
	}
	if stored.Start.Tries != 0 || stored.Start.State != "unknown" || stored.Start.Reason != "starting" || stored.Start.Again < held.expires.UnixMilli()-1 {
		t.Fatal("the message did not wait for the start in flight", stored.Start.Tries, stored.Start.State, stored.Start.Reason, stored.Start.Again, held.expires.UnixMilli())
	}
}

// A start held until a known time is due that much after now; one whose
// hold is not known or already past is due after the shortest retention.
func TestMessageStartHeldAgainAtKeepsTheRemainder(t *testing.T) {
	now := time.Now()
	if got := messageStartHeldAgainAt(now, now.Add(20*time.Second)) - now.UnixMilli(); got != 20000 {
		t.Fatal(got)
	}
	if got := messageStartHeldAgainAt(now, now.Add(-time.Second)) - now.UnixMilli(); got != activationRetentionFloor.Milliseconds() {
		t.Fatal(got)
	}
}

// A start whose time runs out while it is authorised again after waiting
// for another start of its receiver is refused "starting", which is no
// final answer.
func TestMessagesStartRecheckOutOfTimeIsStarting(t *testing.T) {
	h, key, r, _, _ := chatStartFixture(t)
	allowMessageStartFixture(t, h, key, r)
	entered, release := make(chan applicationMessageStartRequest, 1), make(chan struct{})
	var once atomic.Bool
	launch := h.directory.launchMessageStart
	h.directory.launchMessageStart = func(ctx context.Context, req applicationMessageStartRequest, check func(context.Context) error) error {
		if once.CompareAndSwap(false, true) {
			entered <- req
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return launch(ctx, req, check)
	}
	if err := h.progressMessageStart(context.Background(), key, r); err != nil {
		t.Fatal(err)
	}
	var first applicationMessageStartRequest
	select {
	case first = <-entered:
	case <-testWait(t):
		t.Fatal("the first start never launched")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	second := first
	second.Attempt, second.Message = first.Attempt+"-second", first.Message+"-second"
	validate, checks := first.Validate, 0
	second.Validate = func(c context.Context) error {
		checks++
		if checks == 2 {
			// The start's time runs out during the check after the wait.
			cancel()
			return c.Err()
		}
		return validate(c)
	}
	h.directory.messageStartHeldWait = func() { close(release) }
	got := h.directory.startMessageReceiver(ctx, second)
	h.messageStarts.wait()
	if checks != 2 || got.State != "refused" || got.Reason != "starting" {
		t.Fatal("a recheck out of time was not answered starting", checks, got.State, got.Reason)
	}
}
