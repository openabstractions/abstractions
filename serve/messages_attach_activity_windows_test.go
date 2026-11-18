package main

import (
	"context"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstraction-facade/go/grants"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Every woken turn has an Activity row naming the chat's folder label,
// never a path, and carrying the exact start permit the
// person can revoke from that row.
func TestMessageStartActivityNamesFolderAndPermit(t *testing.T) {

	h, key, r, calls := chatStartFixture(t)
	sink := &messageAuditSink{}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	if err := h.messages.updateMessageNotice(context.Background(), key, r.Token, func(current *messageRecord) {
		entry, err := h.messageAudit.prepare(current)
		if err != nil {
			t.Fatal(err)
		}
		current.Audit = entry
	}); err != nil {
		t.Fatal(err)
	}
	current, err := h.messages.readRecord(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	resource := allowMessageStartFixture(t, h, key, current)
	if err := h.progressMessageStartSettled(context.Background(), key, current); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("attach start", calls.Load())
	}
	var row map[string]string
	for _, record := range sink.records {
		if record.Attrs["message_id"] == r.ID+":start" {
			row = record.Attrs
		}
	}
	if row == nil || row["to_folder"] != "work" || row["permit_action"] != grants.ApplicationMessageStartAction || row["permit_resource"] != resource || row["permit_program"] != r.Actor.Program || row["account"] != r.Actor.Account {
		t.Fatal("start Activity row", row)
	}
	// The row's permit is the one the start ran under: revoking it ends the
	// direction, and the next question asks the person again.
	if err := h.messageRights.policy.Revoke(rights.Subject{Account: row["account"], Program: row["permit_program"]}, row["permit_action"], row["permit_resource"]); err != nil {
		t.Fatal(err)
	}
	if got := h.messageRights.decide(context.Background(), rights.Subject{Account: r.Actor.Account, Program: r.Actor.Program}, grants.ApplicationMessageStartAction, resource).Outcome; got != rights.DecisionOutcomeNotGranted {
		t.Fatal("revoked from the Activity row but still", got)
	}
}

// A start permit the person answers with Never from the woken turn's
// Activity row refuses the next start: nothing is claimed and nobody is
// asked again.
func TestMessagesChatStartActivityRowAndRevocation(t *testing.T) {
	h, key, r, calls := chatStartFixture(t)
	sink := &messageAuditSink{}
	if err := h.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer h.messageAudit.close()
	audited := func(key string, r *messageRecord) *messageRecord {
		t.Helper()
		if err := h.messages.updateMessageNotice(t.Context(), key, r.Token, func(current *messageRecord) {
			entry, err := h.messageAudit.prepare(current)
			if err != nil {
				t.Fatal(err)
			}
			current.Audit = entry
		}); err != nil {
			t.Fatal(err)
		}
		current, err := h.messages.readRecord(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	current := audited(key, r)
	allowMessageStartFixture(t, h, key, current)
	if err := h.progressMessageStartSettled(t.Context(), key, current); err != nil || calls.Load() != 1 {
		t.Fatal("chat start", err, calls.Load())
	}
	row := map[string]string{}
	for _, record := range sink.records {
		if record.Attrs["message_id"] == r.ID+":start" && record.Attrs["permit_resource"] != "" {
			row = record.Attrs
		}
	}
	if row["permit_resource"] == "" || row["permit_action"] == "" || row["permit_program"] == "" {
		t.Fatal("Activity row without its permit", row)
	}
	if err := h.messageRights.policy.Set(rights.Subject{Account: r.Actor.Account, Program: row["permit_program"]}, row["permit_action"], row["permit_resource"], false); err != nil {
		t.Fatal(err)
	}
	request, err := decodeRetainedMessageRequest(r.Spec)
	if err != nil {
		t.Fatal(err)
	}
	request.IdempotencyKey, request.Subject, request.Body = "second-question", "second", "second private body"
	if got := h.messages.accept(t.Context(), r.Actor, r.Receiver, *request, false, ""); got.Outcome != msg.OutcomeSent {
		t.Fatal(got)
	}
	nextKey := h.messages.key(r.Actor, request.IdempotencyKey)
	next, err := h.messages.readRecord(t.Context(), nextKey)
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	h.messageRights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		asked++
		return "pending"
	}
	if err := h.progressMessageStartSettled(t.Context(), nextKey, audited(nextKey, next)); err != nil {
		t.Fatal(err)
	}
	stored, err := h.messages.readRecord(t.Context(), nextKey)
	if err != nil || stored.Start != nil || asked != 0 || calls.Load() != 1 {
		t.Fatal("a revoked direction started or asked again", stored, asked, calls.Load(), err)
	}
}
