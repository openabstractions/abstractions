//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// TestFirstMessageAsksWhileARegistrationWriteClearsTheFacts: a registration
// write that clears the messaging facts between their preparation and the
// question's admission, as the Turn on after a connect Allow does, still
// holds the first message and asks the person once.
func TestFirstMessageAsksWhileARegistrationWriteClearsTheFacts(t *testing.T) {
	f := heldMessagesFixture(t)
	d := f.run.f.a.rights.applications
	cleared := false
	messageAdmitPrepared = func() {
		if !cleared {
			cleared = true
			d.roles.Store(nil)
		}
	}
	t.Cleanup(func() { messageAdmitPrepared = nil })
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	held, err := sender.Send(instance, "source", messagesStateRequest(f, "first-after-connect", msg.KindNote))
	if err != nil || held.Outcome != msg.OutcomeSent || !held.AwaitingPermission {
		t.Fatalf("the first message after the facts were cleared answered %+v %v, want it held for the person", held, err)
	}
	if !cleared {
		t.Fatal("the stop point did not run: the send asked no question about the message")
	}
	if ids := heldMessageQuestions(t, f, "app:other-agent"); len(ids) != 1 {
		t.Fatal("one question for the first message", ids)
	}
}
