//go:build windows

package main

import (
	"context"
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// messagesLeavingReceiver is a copy of r whose caller leaves when the store
// reaches the boundary at.
func messagesLeavingReceiver(t *testing.T, f *messagesObserveRun, r *messagesReceiver, at string) *messagesReceiver {
	t.Helper()
	ctx, leave := context.WithCancel(f.run.ctx)
	t.Cleanup(leave)
	c := *r
	c.ctx = ctx
	f.store.boundary = func(point string) error {
		if point == at {
			leave()
		}
		return nil
	}
	t.Cleanup(func() { f.store.boundary = nil })
	return &c
}

func TestMessagesSendFinishesRecordsWhenCallerLeavesAtAcceptance(t *testing.T) {
	f := messagesObserveFixture(t)
	si, _ := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	messagesStateOpen(t, f, f.other, "other-agent", "target")
	// The runtime audits messages to its own log.
	sink := &messageAuditSink{}
	if err := f.reader.host.configureMessageAudit(sink); err != nil {
		t.Fatal(err)
	}
	defer f.reader.host.messageAudit.close()
	sender := messagesLeavingReceiver(t, f, f.reader, "index_published")
	sent, err := sender.Send(si, "source", messagesStateRequest(f, "leave-after-acceptance", msg.KindQuestion))
	f.store.boundary = nil
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal("accepted send lost its receipt", sent, err)
	}
	if sender.ctx.Err() == nil {
		t.Fatal("caller never left at the acceptance boundary")
	}
	record, _, err := f.store.readByID(t.Context(), sent.MessageID)
	if err != nil || record == nil || record.Audit == nil || !record.AuditDone || len(sink.records) != 1 {
		t.Fatal("accepted send left its audit unflushed", record, err)
	}
	peers, err := f.store.threads(t.Context(), record.Actor.Account, messageChat{Program: "app:native-agent", Context: record.Actor.returnContext()})
	if err != nil || len(peers) != 1 || peers[0].Program != "app:other-agent" || peers[0].Context != "target" {
		t.Fatal("accepted send left no thread row", peers, err)
	}
}

func TestMessagesReplyFinishesPinnedReplyWhenCallerLeaves(t *testing.T) {
	f := messagesObserveFixture(t)
	si, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	ri, _ := messagesStateOpen(t, f, f.other, "other-agent", "target")
	sent, err := sender.Send(si, "source", messagesStateRequest(f, "leave-after-pin", msg.KindQuestion))
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent, err)
	}
	replier := messagesLeavingReceiver(t, f, f.other, "simple_reply_pinned")
	answer, err := replier.Reply(ri, "target", sent.MessageID, "answer")
	f.store.boundary = nil
	if err != nil || answer.Outcome != msg.OutcomeSent {
		t.Fatal("pinned reply was never sent", answer, err)
	}
	if replier.ctx.Err() == nil {
		t.Fatal("caller never left at the pin boundary")
	}
	question, key, err := f.store.readByID(t.Context(), sent.MessageID)
	if err != nil || question == nil {
		t.Fatal(question, err)
	}
	state, err := f.store.currentState(t.Context(), key, question)
	if err != nil || state.TaskState != msg.TaskStateCompleted {
		t.Fatal("answered question left pinned", state, err)
	}
	if question.Delivery == nil || question.Delivery.State != msg.DeliveryDelivered {
		t.Fatal("answered question left undelivered", question.Delivery)
	}
	if page, err := sender.Wait(si, "source", msg.ViewBody, "", "", 0); err != nil || !messagesReceiverHasReply(page, "answer") {
		t.Fatal("asker never received the reply", page, err)
	}
}
