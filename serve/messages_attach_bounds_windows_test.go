package main

import (
	"context"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// VISION 2026-10-31: C-68's bounds carry over to waking existing sessions.
// A note never starts a turn; one start per receiver per hour, also across
// two different sessions of that receiver, where the hour's limit holds the
// second start for a later try.
func TestMessagesAttachStartKeepsC68Bounds(t *testing.T) {
	h, key, r, calls := chatStartFixture(t)
	other, otherErr := h.messages.contextForChat(context.Background(), h.directory.owner, r.Receiver, "22222222-2222-4222-8222-222222222222", retainedChatOf(t, "22222222-2222-4222-8222-222222222222"))
	if otherErr != nil {
		t.Fatal(otherErr)
	}
	allowMessageStartFixture(t, h, key, r)
	// The person set one start an hour; the standard is no limit.
	h.messageStartSettings = func(context.Context, string) (messageStartSettings, error) {
		return messageStartSettings{Questions: true, Receiver: true, PerHour: 1}, nil
	}
	send := func(requestKey, contextName string, kind msg.Kind) (string, *messageRecord) {
		t.Helper()
		request := msg.SendRequest{To: "app:receiver", Context: contextName, Kind: kind, Subject: "s", Body: "b", IdempotencyKey: requestKey, ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli()}
		if kind == msg.KindQuestion {
			request.AnswerByUnixMs = time.Now().Add(exampleAnswerBy).UnixMilli()
		}
		if got := h.messages.accept(context.Background(), r.Actor, r.Receiver, request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(requestKey, got)
		}
		k := h.messages.key(r.Actor, requestKey)
		record, err := h.messages.readRecord(context.Background(), k)
		if err != nil || record == nil {
			t.Fatal(requestKey, err)
		}
		return k, record
	}
	noteKey, note := send("note", chatFixtureContext(t, r), msg.KindNote)
	if err := h.progressMessageStartSettled(context.Background(), noteKey, note); err != nil || calls.Load() != 0 {
		t.Fatal("a note woke a session", err, calls.Load())
	}
	if err := h.progressMessageStartSettled(context.Background(), key, r); err != nil || calls.Load() != 1 {
		t.Fatal("first question", err, calls.Load())
	}
	secondKey, second := send("second", other, msg.KindQuestion)
	if err := h.progressMessageStartSettled(context.Background(), secondKey, second); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("a second session of the same receiver started within the hour", calls.Load())
	}
	// The first session's program has ended; the second start comes due and
	// meets the hour's limit.
	stored, err := h.messages.readRecord(context.Background(), secondKey)
	if err != nil || stored.Start == nil {
		t.Fatal(stored, err)
	}
	if !h.directory.lock(context.Background()) {
		t.Fatal("lock")
	}
	delete(h.directory.attempts, "receiver")
	h.directory.unlock()
	later := time.UnixMilli(max(stored.Start.Again, time.Now().UnixMilli())).Add(time.Second)
	h.messages.now = func() time.Time { return later }
	if err := h.progressMessageStartSettled(context.Background(), secondKey, stored); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("a second session of the same receiver started within the hour", calls.Load())
	}
	stored, err = h.messages.readRecord(context.Background(), secondKey)
	// The hour's limit holds the start for a later try; it is not final.
	if err != nil || stored.Start == nil || stored.Start.State != "unknown" || stored.Start.Reason != "reservation" || stored.Start.Again == 0 {
		t.Fatal("the hour's limit did not hold the second start", stored, err)
	}
	raw, err := cas.ReadLimitContext(context.Background(), h.messages.pairPath(r.Actor, r.Receiver), messageIndexLimit)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := readMessagePair(raw)
	if err != nil || len(pair.Starts) != 2 {
		t.Fatal("each start attempt is charged to the pair budget", pair.Starts, err)
	}
}
