package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessagesStartActivityUsesOneCanonicalPrivateRow(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	request.Kind, request.AnswerByUnixMs = msg.KindQuestion, now.Add(time.Minute).UnixMilli()
	sink := &messageAuditSink{}
	h := &applicationsHost{messages: s}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	if got := s.accept(context.Background(), actor, "native-receiver", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	r, err := s.readRecord(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.updateMessageNotice(context.Background(), key, r.Token, func(current *messageRecord) {
		current.Start = &messageStartAttempt{Resource: "app:claude/start:" + strings.Repeat("a", 64), Attempt: strings.Repeat("b", 64), State: "unknown", At: now.UnixMilli()}
	}); err != nil {
		t.Fatal(err)
	}
	r, err = s.readRecord(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := h.flushMessageStartAudit(context.Background(), key, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.records) != 1 || sink.records[0].Attrs["message_id"] != r.ID+":start" || sink.records[0].Attrs["outcome"] != "receiver_start_unknown" {
		t.Fatal(sink.records)
	}
	raw, err := json.Marshal(sink.records)
	if err != nil || bytes.Contains(raw, []byte(request.Body)) || bytes.Contains(raw, []byte(request.Subject)) {
		t.Fatal("startup activity disclosed message text", err)
	}
}

func TestMessagesStartPairChargeIsDurableAndIdempotent(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	request.Kind, request.AnswerByUnixMs = msg.KindQuestion, now.Add(time.Minute).UnixMilli()
	sent := s.accept(context.Background(), actor, "native-receiver", request, false, "")
	if sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent)
	}
	key := s.key(actor, request.IdempotencyKey)
	r, err := s.readRecord(context.Background(), key)
	if err != nil || r == nil {
		t.Fatalf("read canonical question: %v", err)
	}
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			if ok, err := s.chargeMessageStart(context.Background(), key, r); err != nil || !ok {
				t.Errorf("charge %v %v", ok, err)
			}
		}()
	}
	workers.Wait()
	reopened, err := openMessageStore(s.dir+"/..", s.now)
	if err != nil {
		t.Fatal(err)
	}
	want := []messageStartCharge{{Key: key, Token: r.Token, At: now.UnixMilli()}}
	if p := messagesReadPair(t, reopened, actor, "native-receiver"); !slices.Equal(p.Starts, want) {
		t.Fatalf("reopened launch charges = %+v, want %+v", p.Starts, want)
	}
	if ok, err := reopened.chargeMessageStart(context.Background(), key, r); err != nil || !ok {
		t.Fatal(ok, err)
	}
	// An ordinary question still recovers and preserves the existing launch charge.
	request.IdempotencyKey, request.Body = "second", "different"
	if got := reopened.accept(context.Background(), actor, "native-receiver", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	if p := messagesReadPair(t, reopened, actor, "native-receiver"); !slices.Equal(p.Starts, want) {
		t.Fatalf("launch charges after ordinary question = %+v, want %+v", p.Starts, want)
	}
}

// A pair keeps no count limit of its own: every request's start is charged,
// and charging one request again adds no second start.
func TestMessagesStartChargesEachRequestOnceWithoutAPairLimit(t *testing.T) {
	s, now, actor, request := messagesStoreFixture(t)
	request.Kind, request.AnswerByUnixMs = msg.KindQuestion, now.Add(time.Minute).UnixMilli()
	const requests = 21
	want := make([]messageStartCharge, 0, requests)
	var first *messageRecord
	var firstKey string
	for i := range requests {
		request.IdempotencyKey = string(rune('a' + i))
		request.Body = request.IdempotencyKey
		if got := s.accept(context.Background(), actor, "native-receiver", request, false, ""); got.Outcome != msg.OutcomeSent {
			t.Fatal(got)
		}
		key := s.key(actor, request.IdempotencyKey)
		r, err := s.readRecord(context.Background(), key)
		if err != nil || r == nil {
			t.Fatalf("read canonical question %d: %v", i+1, err)
		}
		charged, err := s.chargeMessageStart(context.Background(), key, r)
		if err != nil || !charged {
			t.Fatalf("launch charge %d = %v, %v", i+1, charged, err)
		}
		want = append(want, messageStartCharge{Key: key, Token: r.Token, At: now.UnixMilli()})
		if i == 0 {
			first, firstKey = r, key
		}
	}
	if charged, err := s.chargeMessageStart(context.Background(), firstKey, first); err != nil || !charged {
		t.Fatalf("charging the first request again = %v, %v", charged, err)
	}
	if p := messagesReadPair(t, s, actor, "native-receiver"); !slices.Equal(p.Starts, want) {
		t.Fatalf("launch charges = %+v, want %+v", p.Starts, want)
	}
}

func TestMessagesStartNotesAndRepliesNeverPrepareProfiles(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	if got := s.accept(ctx, actor, "native-receiver", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	note, err := s.readRecord(ctx, key)
	if err != nil || note == nil {
		t.Fatal(note, err)
	}
	h := &applicationsHost{messages: s}
	if err := h.progressMessageStartSettled(ctx, key, note); err != nil {
		t.Fatal("default settings admitted a note start", err)
	}

	request.Kind = msg.KindReply
	reply := &messageRecord{Actor: actor, Spec: msg.EncodeSendRequest(&request)}
	s.inspect = func(op string, _ int) {
		if op == "record_read" {
			t.Fatal("a reply reached the startup record reader")
		}
	}
	if err := h.progressMessageStartSettled(ctx, s.key(actor, "unpublished-reply"), reply); err != nil {
		t.Fatal(err)
	}
}
