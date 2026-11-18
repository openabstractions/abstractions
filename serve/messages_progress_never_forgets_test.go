package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A record whose progress keeps failing past the recovery attempts is still
// deliverable: the pass schedules it again, further apart, until it expires.
func TestMessagesProgressNeverForgetsAFailingRecord(t *testing.T) {
	s, _, actor, request := messagesStoreFixture(t)
	ctx := t.Context()
	h := &applicationsHost{messages: s, ctx: ctx}
	sink := &subscriberAuditSink{fail: 1 << 20}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.messageAudit.close)
	if got := s.accept(ctx, actor, "native-claude", request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	key := s.key(actor, request.IdempotencyKey)
	stored, err := s.readRecord(ctx, key)
	if err != nil || stored == nil {
		t.Fatal(stored, err)
	}
	id := messageExpiryIdentity{key, stored.Token}
	due := messageProgressDeadlines{answer: map[messageExpiryIdentity]int64{}, forward: map[messageExpiryIdentity]int64{}, retry: map[messageExpiryIdentity]messageProgressRetry{},
		verify: map[messageExpiryIdentity]messageProgressRetry{}, forwardRetry: map[messageExpiryIdentity]int{}, waitingStart: map[messageExpiryIdentity]string{}}
	retrying := map[messageExpiryIdentity]int{id: messageProgressRecoveryAttempts + 5}
	_ = h.reconcileMessageChanges(ctx, []messagePointer{{Key: key, Token: stored.Token, ExpiresUnixMs: stored.ExpiresUnixMs}}, &due, retrying)
	if _, ok := due.retry[id]; !ok {
		t.Fatal("a deliverable record was given up after its recovery attempts")
	}
}

// A stored message whose own record cannot be read back is still answered
// sent, with its id.
func TestMessagesSendStaysSentWhenItsRecordIsUnreadable(t *testing.T) {
	s, _, _, _ := messagesStoreFixture(t)
	r := &messagesReceiver{host: &applicationsHost{messages: s, ctx: t.Context()}, ctx: t.Context()}
	got := r.projectSendReceipt(msg.SendResult{Outcome: msg.OutcomeSent, MessageID: "stored-but-unread", ContextID: "c"})
	if got.Outcome != msg.OutcomeSent || got.MessageID != "stored-but-unread" || got.ReceiverWatching {
		t.Fatalf("a stored message answered %+v", got)
	}
}

// The progress loop's decisions carry no cut of OA's own; a caller without a
// deadline still gets decisionBudget.
func TestBackgroundDecisionsHaveNoOwnCut(t *testing.T) {
	step, cancel := decisionStep(withOwnedBackgroundWork(t.Context()))
	defer cancel()
	if _, ok := step.Deadline(); ok {
		t.Fatal("the progress loop's decision got a deadline of its own")
	}
	plain, cancelPlain := decisionStep(t.Context())
	defer cancelPlain()
	if _, ok := plain.Deadline(); !ok {
		t.Fatal("a caller without a deadline lost decisionBudget")
	}
}
