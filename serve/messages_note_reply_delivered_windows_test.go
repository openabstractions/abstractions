//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A note its receiver answers reached that receiver, also when the receiver
// never read it through its inbox. Anyone else answering it changes nothing.
func TestMessagesNoteAnsweredByItsReceiverIsDelivered(t *testing.T) {
	f := messagesObserveFixture(t)
	si, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	ri, receiver := messagesStateOpen(t, f, f.other, "other-agent", "target")
	note, err := sender.Send(si, "source", messagesStateRequest(f, "ping-note", msg.KindNote))
	if err != nil || note.Outcome != msg.OutcomeSent {
		t.Fatal(note, err)
	}
	delivered := func() bool {
		record := replyExpiryRecord(t, f, note.MessageID)
		return record.Delivery != nil && record.Delivery.State == msg.DeliveryDelivered
	}
	if delivered() {
		t.Fatal("the note was delivered before anyone read it")
	}
	if out, err := sender.Reply(si, "source", note.MessageID, "own"); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("the sender replied to its own note", out, err)
	}
	if delivered() {
		t.Fatal("a reply by someone other than the receiver marked the note delivered")
	}
	reply, err := receiver.Reply(ri, "target", note.MessageID, "pong")
	if err != nil || reply.Outcome != msg.OutcomeSent {
		t.Fatal("the receiver's reply", reply, err)
	}
	if !delivered() {
		t.Fatal("the note its receiver answered is not delivered")
	}
}
