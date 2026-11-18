//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A turn wake whose key does not parse still ends the person's start of the
// chat: the turn it reports is not the person's.
func TestUnreadableWakeKeyEndsThePersonsStart(t *testing.T) {
	f := messagesObserveFixture(t)
	const chat = "person-turn-bad-key"
	a, client := messagesStateOpen(t, f, f.reader, "native-agent", chat)
	if out, err := client.PersonTurn(a, chat); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
	if !f.run.d.personTurns.held("native-agent", chat, a) {
		t.Fatal("the person's start is not held")
	}
	if out, err := client.TurnWake(a, chat, "not-a-wake-key"); err != nil || out.Outcome != msg.OutcomeInvalid {
		t.Fatal("unreadable key", out, err)
	}
	if f.run.d.personTurns.held("native-agent", chat, a) {
		t.Fatal("a wake with an unreadable key left the person's start held")
	}
}
