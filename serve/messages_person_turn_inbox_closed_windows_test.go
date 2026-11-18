//go:build windows

package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Closing a chat's inbox removes the person's start its instance reported.
func TestClosedInboxDropsThePersonsStart(t *testing.T) {
	f := messagesObserveFixture(t)
	const chat = "person-turn-closed"
	a, client := messagesStateOpen(t, f, f.reader, "native-agent", chat)
	if out, err := client.PersonTurn(a, chat); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
	d := f.run.d
	d.mu.Lock()
	key := "native-agent\x00" + chat
	row := d.nativeInboxes.rows[key]
	if row == nil {
		d.mu.Unlock()
		t.Fatal("no inbox row")
	}
	d.nativeInboxes.retireLocked(key, row)
	d.mu.Unlock()
	d.personTurns.mu.Lock()
	_, kept := d.personTurns.rows[key]
	d.personTurns.mu.Unlock()
	if kept {
		t.Fatal("the closed inbox's person start stayed")
	}
}
