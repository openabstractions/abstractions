//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// TestMessagesReceiverReadReleasesAllowedHeldMessage: a send held for the
// person's permission reaches the receiving chat once the person allows it.
// The receiving chat's own header read finds it, with no further call from
// the sender.
func TestMessagesReceiverReadReleasesAllowedHeldMessage(t *testing.T) {
	f := messagesObserveFixture(t, true)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	held, err := sender.Send(instance, "source", messagesStateRequest(f, "held-read", msg.KindNote))
	if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
		t.Fatal(held, err)
	}
	before := f.other.headersWait("target", "", 0)
	for _, h := range before.Headers {
		if h.MessageID == held.MessageID {
			t.Fatal("a held message reached the receiving chat before the person answered", before)
		}
	}
	messagesReceiverPersonAllow(t, f.run, "app:other-agent")
	page := f.other.headersWait("target", "", 0)
	if page.Outcome != msg.OutcomePage {
		t.Fatal("receiving chat read", page)
	}
	for _, h := range page.Headers {
		if h.MessageID == held.MessageID {
			return
		}
	}
	t.Fatal("the allowed message is missing from the receiving chat's read", page)
}
