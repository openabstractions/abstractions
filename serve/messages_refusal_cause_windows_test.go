package main

import (
	"sync"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
)

type lockedAuditSink struct {
	mu      sync.Mutex
	records []logstore.Record
}

func (s *lockedAuditSink) Write(record logstore.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, record)
	return nil
}

// TestMessagesRefusedLineNamesItsCause: a held send the person blocks is
// refused, and its undelivered log line names the rights decision and the
// check that refused it.
func TestMessagesRefusedLineNamesItsCause(t *testing.T) {
	f := messagesObserveFixture(t, true)
	sink := &lockedAuditSink{}
	if err := f.reader.host.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := messagesStateRequest(f, "refusal-cause", msg.KindNote)
	held, err := sender.Send(instance, "source", request)
	if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
		t.Fatal(held, err)
	}
	history, _, err := f.run.f.a.book.ApplicationHistory()
	if err != nil {
		t.Fatal(err)
	}
	id := ""
	for _, record := range history {
		if record.Pending() && messagePermissionRecord(f.self.Account, record, "app:other-agent") {
			id = record.ID
		}
	}
	if id == "" {
		t.Fatal("missing person question")
	}
	if _, _, err = f.run.f.a.book.AnswerApplication(id, "never"); err != nil {
		t.Fatal(err)
	}
	if err = f.run.f.a.rights.policy.Set(f.self, ActionApplicationMessage, "app:other-agent", false); err != nil {
		t.Fatal(err)
	}
	// The receipt replay reconciles the hold with the person's answer.
	if _, err = sender.Send(instance, "source", request); err != nil {
		t.Fatal(err)
	}
	record, key, err := f.store.readByID(f.run.ctx, held.MessageID)
	if err != nil || record == nil || record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonRefused {
		t.Fatal("refusal not recorded", record, err)
	}
	if err = f.reader.host.flushMessageAudit(f.run.ctx, key, record.Token); err != nil {
		t.Fatal(err)
	}
	sink.mu.Lock()
	defer sink.mu.Unlock()
	for _, line := range sink.records {
		if line.Attrs["message_id"] == held.MessageID && line.Attrs["undelivered_reason"] == string(msg.UndeliveredReasonRefused) {
			if line.Attrs["refusal_decision"] != "denied" || line.Attrs["refusal_cause"] != "rights" {
				t.Fatal("refused line without its cause", line.Attrs)
			}
			return
		}
	}
	t.Fatal("no refused line", sink.records)
}
