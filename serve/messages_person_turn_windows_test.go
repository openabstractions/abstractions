//go:build windows

package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessagesNativePersonTurnResetsOnlyItsProvenChat(t *testing.T) {
	f := messagesObserveFixture(t)
	f.store.loopLimit = func(context.Context, string) (int, error) { return 6, nil }
	const left, right = "left-person-turn", "right-person-turn"
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	parent, err := first.Send(a, left, msg.SendRequest{
		To: "app:other-agent", Context: right, Kind: msg.KindNote, Body: "new work",
		IdempotencyKey: "work", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli(),
	})
	if err != nil || parent.Outcome != msg.OutcomeSent {
		t.Fatal(parent, err)
	}
	for i := range 5 {
		client, instance, chat := second, b, right
		if i%2 != 0 {
			client, instance, chat = first, a, left
		}
		parent, err = client.Reply(instance, chat, parent.MessageID, fmt.Sprintf("reply %d", i))
		if err != nil || parent.Outcome != msg.OutcomeSent {
			t.Fatal(i, parent, err)
		}
	}
	assertStopped := func(body string) {
		t.Helper()
		out, err := first.Reply(a, left, parent.MessageID, body)
		if err != nil || out.Outcome != msg.OutcomeForbidden || out.Reason != "loop" {
			t.Fatal(out, err)
		}
	}
	assertStopped("sixth reply")
	if out, err := first.TurnWake(a, left, ""); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("turn ended", out, err)
	}
	if out, err := second.PersonTurn(a, left); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("another native process", out, err)
	}
	if out, err := first.PersonTurn(a, right); err != nil || out.Outcome != msg.OutcomeForbidden {
		t.Fatal("another chat", out, err)
	}
	assertStopped("still stopped")
	if out, err := first.PersonTurn(a, left); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("owned person turn", out, err)
	}
	out, err := first.Reply(a, left, parent.MessageID, "continued work")
	if err != nil || out.Outcome != msg.OutcomeSent || out.ContextID != parent.ContextID {
		t.Fatal(out, err)
	}
}
