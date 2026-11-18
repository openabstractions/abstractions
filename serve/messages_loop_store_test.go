package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cas "github.com/openabstractions/abstraction-cas/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type messageLoopFixture struct {
	store   *messageStore
	request msg.SendRequest
	people  [2]messageActor
	current msg.SendResult
}

// messageLoopTestContext carries the test's deadline, so the reply loop
// counter takes its wait from the test as from a dated caller.
func messageLoopTestContext(t *testing.T) context.Context {
	ctx, cancel := runtimeTestContext(t, t.Context())
	t.Cleanup(cancel)
	return ctx
}

func setMessageLoopFixtureLimit(t *testing.T, store *messageStore, limit int) {
	t.Helper()
	ctx := messageLoopTestContext(t)
	_, revision, err := store.readMessageLoopSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.replaceMessageLoopSetting(ctx, revision, "", &limit, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	store.loopLimit = store.configuredMessageLoopLimit
}

func newMessageLoopFixture(t *testing.T, store *messageStore, request msg.SendRequest, seed string) *messageLoopFixture {
	t.Helper()
	f := &messageLoopFixture{store: store, request: request, people: [2]messageActor{
		{Account: "person", Program: filepath.Join(store.dir, "native-left.exe"), Application: "left", Context: "left-chat"},
		{Account: "person", Program: filepath.Join(store.dir, "native-right.exe"), Application: "right", Context: "right-chat"},
	}}
	request.To, request.Context, request.Body, request.IdempotencyKey = "app:right", "right-chat", seed, "seed"
	f.current = store.accept(t.Context(), f.people[0], f.people[1].Program, request, false, "")
	if f.current.Outcome != msg.OutcomeSent {
		t.Fatal(f.current)
	}
	return f
}

func (f *messageLoopFixture) reply(ctx context.Context, direction int, body, key string) msg.SendResult {
	a, b := f.people[direction], f.people[1-direction]
	request := f.request
	request.To, request.Context, request.ReplyTo = "app:"+b.Application, b.Context, f.current.MessageID
	request.Body, request.IdempotencyKey = body, key
	out := f.store.accept(ctx, a, b.Program, request, false, f.current.ContextID)
	if out.Outcome == msg.OutcomeSent {
		f.current = out
	}
	return out
}

func TestMessageLoopAlternationRepeatAndPersonReset(t *testing.T) {
	for _, test := range []struct {
		name, seed string
		bodies     []string
	}{
		{"unique", "start work", []string{"one", "two", "three", "four", "five", "six"}},
		{"repeated", "  THANKS ", []string{"thanks", "Thanks", "  thanks  "}},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, _, _, request := messagesStoreFixture(t)
			setMessageLoopFixtureLimit(t, s, 6)
			ctx := messageLoopTestContext(t)
			f := newMessageLoopFixture(t, s, request, test.seed)
			sink := &messageAuditSink{}
			h := &applicationsHost{messages: s}
			if err := h.configureMessageAudit(sink); err != nil {
				t.Fatal(err)
			}
			for i, body := range test.bodies {
				got := f.reply(ctx, (i+1)%2, body, fmt.Sprint(i))
				if i == len(test.bodies)-1 {
					if got.Outcome != msg.OutcomeForbidden || got.Reason != "loop" {
						t.Fatal(i, got)
					}
					continue
				}
				if got.Outcome != msg.OutcomeSent {
					t.Fatal(i, got)
				}
			}
			got := f.reply(ctx, len(test.bodies)%2, "another empty reply", "retry")
			if got.Reason != "loop" {
				t.Fatal(got)
			}
			stops, err := s.messageLoopStops(ctx)
			if err != nil || len(stops) != 1 {
				t.Fatal(stops, err)
			}
			for range 2 {
				if err := h.flushMessageLoopActivity(ctx); err != nil {
					t.Fatal(err)
				}
			}
			entries := sink.records
			if len(entries) != 1 || entries[0].Attrs["conversation"] != f.current.ContextID ||
				entries[0].Attrs["message_id"] != "loop-"+stops[0].StopID || entries[0].Attrs["outcome"] != "loop" ||
				entries[0].Attrs["content_hmac"] != "" || entries[0].Attrs["body"] != "" {
				t.Fatal(entries)
			}
			allow := func() error { return nil }
			owner := f.people[0].Account
			if reset, err := s.resetMessageLoop(ctx, owner, stops[0].Conversation, strings.Repeat("0", 48), allow); err != nil || reset {
				t.Fatal(reset, err)
			}
			if reset, err := s.resetMessageLoop(ctx, owner+"-other", stops[0].Conversation, stops[0].StopID, allow); err != nil || reset {
				t.Fatal("other account continued the loop", reset, err)
			}
			if reset, err := s.resetMessageLoop(ctx, owner, stops[0].Conversation, stops[0].StopID, allow); err != nil || !reset {
				t.Fatal(reset, err)
			}
			if got := f.reply(ctx, len(test.bodies)%2, "continued", "resume"); got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
			if err := s.resetMessageLoopsForChat(ctx, f.people[0].Account, f.people[0].Program, f.people[0].Context); err != nil {
				t.Fatal(err)
			}
			if stops, err := s.messageLoopStops(ctx); err != nil || len(stops) != 0 {
				t.Fatal(stops, err)
			}
			if got := f.reply(ctx, (len(test.bodies)+1)%2, "fresh work reply", "after-person"); got.Outcome != msg.OutcomeSent {
				t.Fatal(got)
			}
		})
	}
}

func TestMessageLoopSettingsAndCorruptCounterFailOpen(t *testing.T) {
	ctx := messageLoopTestContext(t)
	s, _, _, request := messagesStoreFixture(t)
	f := newMessageLoopFixture(t, s, request, "seed")
	pair := messageLoopPairKey(f.people[0].Program, f.people[1].Program)
	limit := 24
	s.loopLimit = func(_ context.Context, key string) (int, error) {
		if key == pair {
			return limit, nil
		}
		return messageLoopDefault, nil
	}
	for i := range 23 {
		if got := f.reply(ctx, (i+1)%2, fmt.Sprint(i), fmt.Sprint(i)); got.Outcome != msg.OutcomeSent {
			t.Fatal(i, got)
		}
	}
	if got := f.reply(ctx, 0, "24", "24"); got.Outcome != msg.OutcomeForbidden ||
		got.Reason != "loop" || got.LoopReplies != 24 {
		t.Fatal(got)
	}
	stops, err := s.messageLoopStops(ctx)
	if err != nil || len(stops) != 1 || stops[0].Replies != 24 {
		t.Fatal(stops, err)
	}
	limit = 0
	if got := f.reply(ctx, 0, "off", "off"); got.Outcome != msg.OutcomeSent || got.Reason == "loop" || got.LoopReplies != 0 {
		t.Fatal(got)
	}
	limit = messageLoopDefault
	if err := os.WriteFile(s.loopPath(stops[0].Conversation), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	var trace bytes.Buffer
	out := log.Writer()
	log.SetOutput(&trace)
	defer log.SetOutput(out)
	if got := f.reply(ctx, 1, "passes while damaged", "damaged"); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	if strings.Count(trace.String(), "WARN messages: reply loop counter unavailable") != 1 {
		t.Fatal(trace.String())
	}
}

func TestMessageLoopCanonicalAcceptanceRecoversProvisionalOnce(t *testing.T) {
	// The reply-loop counter takes its budget from the caller's deadline.
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	s, _, _, request := messagesStoreFixture(t)
	setMessageLoopFixtureLimit(t, s, 6)
	f := newMessageLoopFixture(t, s, request, "first")
	s.boundary = func(point string) error {
		if point == "record_published" {
			return errors.New("lost response")
		}
		return nil
	}
	if got := f.reply(ctx, 1, "one", "lost"); got.Outcome != msg.OutcomeUnknown {
		t.Fatal(got)
	}
	s.boundary = nil
	first := f.reply(ctx, 1, "one", "lost")
	if first.Outcome != msg.OutcomeSent {
		t.Fatal(first)
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	reopened.loopLimit = reopened.configuredMessageLoopLimit
	f.store = reopened
	for i := range 5 {
		got := f.reply(ctx, i%2, fmt.Sprintf("new %d", i), fmt.Sprintf("new %d", i))
		if i == 4 {
			if got.Reason != "loop" {
				t.Fatal(i, got)
			}
		} else if got.Outcome != msg.OutcomeSent {
			t.Fatal(i, got)
		}
	}
}

func TestMessageLoopStartupIgnoresPersistedPairPauseAndPreservesAcceptance(t *testing.T) {
	ctx := messageLoopTestContext(t)
	s, _, a, request := messagesStoreFixture(t)
	const receiver = "native-target"
	initial := s.accept(ctx, a, receiver, request, false, "")
	if initial.Outcome != msg.OutcomeSent {
		t.Fatal(initial)
	}
	path := s.pairPath(a, receiver)
	raw, err := cas.ReadLimitContext(ctx, path, messageIndexLimit)
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]json.RawMessage
	if err = json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy["Paused"] = json.RawMessage("true")
	legacy["Count"] = json.RawMessage("20")
	legacy["Chats"] = json.RawMessage("[{\"Scope\":\"retired\",\"Paused\":true}]")
	raw, err = json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = cas.ReplaceLimit(path, messageIndexLimit, raw); err != nil {
		t.Fatal(err)
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal(err)
	}
	if got, found := reopened.lookupReceipt(ctx, a, request); !found || got.MessageID != initial.MessageID {
		t.Fatal(got, found)
	}
	if queued, err := reopened.queueCandidates(ctx, a.Account, receiver, request.Context); err != nil || len(queued) != 1 || queued[0].ID != initial.MessageID {
		t.Fatal(queued, err)
	}
	for i := range 24 {
		request.IdempotencyKey, request.Body = fmt.Sprint(i), fmt.Sprint(i)
		if out := reopened.accept(ctx, a, receiver, request, false, ""); out.Outcome != msg.OutcomeSent {
			t.Fatal(i, out)
		}
	}
	raw, err = cas.ReadLimitContext(ctx, path, messageIndexLimit)
	if err != nil || bytes.Contains(raw, []byte("Paused")) || bytes.Contains(raw, []byte("\"Chats\"")) {
		t.Fatal(string(raw), err)
	}
}

func TestMessageLoopMissingStoreDoesNotBlockRuntimeOrReply(t *testing.T) {
	s, _, _, request := messagesStoreFixture(t)
	f := newMessageLoopFixture(t, s, request, "seed")
	if err := os.WriteFile(s.loopDir(), []byte("directory unavailable"), 0600); err != nil {
		t.Fatal(err)
	}
	reopened, err := openMessageStore(filepath.Dir(s.dir), s.now)
	if err != nil {
		t.Fatal("optional loop store blocked Messages startup", err)
	}
	f.store = reopened
	if got := f.reply(t.Context(), 1, "reply without loop state", "first"); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
}

func TestMessageLoopExpiryAgesOnlyOptionalState(t *testing.T) {
	s, now, _, request := messagesStoreFixture(t)
	setMessageLoopFixtureLimit(t, s, 6)
	ctx := messageLoopTestContext(t)
	f := newMessageLoopFixture(t, s, request, "start")
	for i := range 6 {
		got := f.reply(ctx, (i+1)%2, fmt.Sprintf("reply%d", i), fmt.Sprintf("reply%d", i))
		if i == 5 && got.Reason != "loop" || i < 5 && got.Outcome != msg.OutcomeSent {
			t.Fatal(i, got)
		}
	}
	stops, err := s.messageLoopStops(ctx)
	if err != nil || len(stops) != 1 {
		t.Fatal(stops, err)
	}
	stop := stops[0]
	h := &applicationsHost{messages: s}
	sink := &messageAuditSink{}
	if err = h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	if err = h.flushMessageLoopActivity(ctx); err != nil {
		t.Fatal(err)
	}
	if len(sink.records) != 1 {
		t.Fatal(sink.records)
	}
	p := f.people[0]
	if err := s.resetMessageLoopsForChat(ctx, p.Account, p.Program, p.Context); err != nil {
		t.Fatal(err)
	}
	epochPath := s.loopEpochPath(p.Account, p.Program, p.Context)
	if _, err = os.Stat(epochPath); err != nil {
		t.Fatal(err)
	}
	rowPath := s.loopPath(stop.Conversation)
	if err = s.sweepMessageLoopShard(ctx, stop.Conversation[:2]); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(rowPath); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(2 * 7 * 24 * time.Hour)
	if err = s.sweepMessageLoopShard(ctx, stop.Conversation[:2]); err != nil {
		t.Fatal(err)
	}
	if err = s.sweepMessageLoopShard(ctx, filepath.Base(filepath.Dir(epochPath))); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{rowPath, rowPath + ".lock", s.loopStopPath(stop.Conversation), s.loopStopPath(stop.Conversation) + ".lock", epochPath, epochPath + ".lock"} {
		if _, err = os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(path, err)
		}
	}
	if record, _, err := s.readRetainedByID(ctx, f.current.MessageID); err != nil || record == nil || record.ID != f.current.MessageID {
		t.Fatal("loop sweep touched canonical acceptance", record, err)
	}
}

func TestMessageLoopConcurrentDirectionsShareOneStop(t *testing.T) {
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	s, _, _, request := messagesStoreFixture(t)
	setMessageLoopFixtureLimit(t, s, 6)
	f := newMessageLoopFixture(t, s, request, "establish thread")
	var parents [2]msg.SendResult
	parents[1] = f.current
	for i := range 4 {
		direction := (i + 1) % 2
		out := f.reply(ctx, direction, fmt.Sprintf("body %d", i), fmt.Sprintf("key %d", i))
		if out.Outcome != msg.OutcomeSent {
			t.Fatal(i, out)
		}
		parents[1-direction] = out
	}
	entered, release := make(chan struct{}, 2), make(chan struct{})
	s.boundary = func(point string) error {
		if point != "before_record" {
			return nil
		}
		entered <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	results := make(chan msg.SendResult, 2)
	for i := range 2 {
		a, b := f.people[i], f.people[1-i]
		q := request
		q.To, q.Context, q.ReplyTo = "app:"+b.Application, b.Context, parents[i].MessageID
		q.Body, q.IdempotencyKey = fmt.Sprintf("race %d", i), fmt.Sprintf("race key %d", i)
		go func() { results <- s.accept(ctx, a, b.Program, q, false, parents[i].ContextID) }()
	}
	for range 2 {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(release)
	sent, stopped := 0, 0
	for range 2 {
		select {
		case got := <-results:
			if got.Outcome == msg.OutcomeSent {
				sent++
			} else if got.Outcome == msg.OutcomeForbidden && got.Reason == "loop" {
				stopped++
			} else {
				t.Fatal(got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if sent != 1 || stopped != 1 {
		t.Fatal(sent, stopped)
	}
	sink := &messageAuditSink{}
	h := &applicationsHost{messages: s}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.flushMessageLoopActivity(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.records) != 1 {
		t.Fatal(sink.records)
	}
}
