package main

import (
	"math"
	"runtime"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func serviceEventHeaders(t *testing.T, s *messageStore, actor messageActor) []msg.Header {
	t.Helper()
	ctx := t.Context()
	events, err := s.messageEventCandidates(ctx, actor, s.stateEventCheckFor(actor))
	if err != nil {
		t.Fatal(err)
	}
	var out []msg.Header
	for _, ref := range events {
		h, err := decodeRetainedMessageHeader([]byte(ref.DeliveryReport))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, *h)
	}
	return out
}

func TestServiceEventCoalescesPerSubject(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := t.Context()
	put := func(subject, state string) {
		t.Helper()
		if err := s.publishServiceEvent(ctx, actor, "app:asking", msg.ServiceEvent{Service: serviceEventAsks, Subject: subject, State: state}); err != nil {
			t.Fatal(err)
		}
	}
	put("one", serviceEventStateWaiting)
	put("one", serviceEventStateWaiting)
	put("two", serviceEventStateWaiting)
	put("one", serviceEventStateAnswered)
	headers := serviceEventHeaders(t, s, actor)
	if len(headers) != 2 {
		t.Fatalf("want one record per subject, got %+v", headers)
	}
	states := map[string]string{}
	for _, h := range headers {
		if h.Event == nil || h.From != "app:asking" {
			t.Fatal(h)
		}
		states[h.Event.Subject] = h.Event.State
	}
	if states["one"] != serviceEventStateAnswered || states["two"] != serviceEventStateWaiting {
		t.Fatal(states)
	}
}

func TestOldReaderSeesServiceEventAsBodyFreeNote(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := t.Context()
	if err := s.publishServiceEvent(ctx, actor, "app:asking", msg.ServiceEvent{Service: serviceEventAsks, Subject: "one", State: serviceEventStateWaiting}); err != nil {
		t.Fatal(err)
	}
	events, err := s.messageEventCandidates(ctx, actor, s.stateEventCheckFor(actor))
	if err != nil || len(events) != 1 {
		t.Fatal(events, err)
	}
	permitted := map[string]string{events[0].Key: events[0].Token}
	page, _ := s.deliveryPage(ctx, actor.Account, actor.Program, actor.Context, "worker", "", true, permitted, events)
	if page.Outcome != msg.OutcomePage || len(page.Messages) != 1 {
		t.Fatal(page)
	}
	m := page.Messages[0]
	if m.Body != "" || m.Header.Kind != msg.KindNote || m.Header.Event == nil {
		t.Fatalf("want a body-free note carrying the record, got %+v", m)
	}
	if !serviceEventWakes(&msg.ServiceEvent{Service: serviceEventAsks, State: serviceEventStateAllowed}) || serviceEventWakes(m.Header.Event) {
		t.Fatal("an answer wakes its chat; a waiting approval wakes through its approval wake")
	}
}

func TestPermissionAnswerNoticeCarriesItsRecord(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	if err := s.publishMessageAccessAnswerNotice(t.Context(), actor, "question", "allowed"); err != nil {
		t.Fatal(err)
	}
	headers := serviceEventHeaders(t, s, actor)
	if len(headers) != 1 || headers[0].Event == nil || headers[0].Event.Subject != "question" || headers[0].Event.State != serviceEventStateAllowed {
		t.Fatal(headers)
	}
	if body := messageDeliveryReportBody(&headers[0]); body == "" {
		t.Fatal("the answer notice keeps its sentence")
	}
}

func TestApprovalEventWakesOneChatOnce(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := t.Context()
	for _, state := range []string{serviceEventStateWaiting, serviceEventStateAnswered} {
		if err := s.publishServiceEvent(ctx, actor, "app:asking", msg.ServiceEvent{Service: serviceEventAsks, Subject: "approval", State: state}); err != nil {
			t.Fatal(err)
		}
		headers := serviceEventHeaders(t, s, actor)
		if len(headers) != 1 {
			t.Fatalf("%s: want one approval record, got %+v", state, headers)
		}
		// The approval wake starts the chat's one turn; the record adds no key.
		if messageReportWakes(&headers[0]) {
			t.Fatalf("%s: the approval record projects a second wake", state)
		}
	}
	if err := s.publishMessageAccessAnswerNotice(ctx, actor, "question", "allowed"); err != nil {
		t.Fatal(err)
	}
	woken := 0
	for _, h := range serviceEventHeaders(t, s, actor) {
		if messageReportWakes(&h) {
			woken++
		}
	}
	if woken != 1 {
		t.Fatalf("want the answer alone to wake, got %d", woken)
	}
}

func TestIdleRuntimeRunsNoTimerForEvents(t *testing.T) {
	s, _, actor, _ := messagesStoreFixture(t)
	ctx := t.Context()
	before := runtime.NumGoroutine()
	for _, subject := range []string{"one", "two"} {
		if err := s.publishServiceEvent(ctx, actor, "app:asking", msg.ServiceEvent{Service: serviceEventAsks, Subject: subject, State: serviceEventStateWaiting}); err != nil {
			t.Fatal(err)
		}
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("publishing records started %d goroutines", after-before)
	}
	events, err := s.messageEventCandidates(ctx, actor, s.stateEventCheckFor(actor))
	if err != nil || len(events) != 2 {
		t.Fatal(events, err)
	}
	for _, ref := range events {
		if ref.ExpiresUnixMs != math.MaxInt64 {
			t.Fatalf("a record schedules an expiry: %+v", ref)
		}
	}
}
