//go:build windows

package main

import (
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A turn that reads another app's message holds no person's start.
func TestPeerMessageEndsThePersonsStart(t *testing.T) {
	f := messagesObserveFixture(t)
	const left, right = "peer-left", "peer-right"
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.other, "other-agent", right)
	if out, err := second.PersonTurn(b, right); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
	sent, err := first.Send(a, left, msg.SendRequest{
		To: "app:other-agent", Context: right, Kind: msg.KindNote, Body: "peer work",
		IdempotencyKey: "peer", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli(),
	})
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent, err)
	}
	page, err := second.Wait(b, right, msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) == 0 {
		t.Fatal("wait", page, err)
	}
	if f.run.d.personTurns.held("other-agent", right, b) {
		t.Fatal("the person's start stayed after the turn read a peer's message")
	}
}

// A note from another chat of the same app also ends the person's start.
func TestSameAppChatMessageEndsThePersonsStart(t *testing.T) {
	sameAppOn(t)
	f := messagesDiscoveryFixture(t)
	owner, cwd := f.run.d.owner, t.TempDir()
	bind := func(chat string) string {
		t.Helper()
		launch := &msg.ChatLaunch{Session: chat, Origin: msg.ChatOriginDesktop, Cwd: cwd, Mode: msg.ChatModeDefault}
		if _, err := f.store.contextForChat(f.run.ctx, owner, f.selfProgram, chat, &msg.ChatBinding{ChatID: chat, Launch: launch}); err != nil {
			t.Fatal(err)
		}
		return f.store.chatContextName(owner, f.selfProgram, chat)
	}
	left, right := bind("same-left"), bind("same-right")
	if err := f.reader.host.messageRights.policy.Set(f.self, ActionApplicationMessage, "app:native-agent", true); err != nil {
		t.Fatal(err)
	}
	a, first := messagesStateOpen(t, f, f.reader, "native-agent", left)
	b, second := messagesStateOpen(t, f, f.reader, "native-agent", right)
	if out, err := second.PersonTurn(b, right); err != nil || out.Outcome != msg.OutcomePage {
		t.Fatal("person turn", out, err)
	}
	sent, err := first.Send(a, left, msg.SendRequest{
		To: "app:native-agent", Context: right, Kind: msg.KindNote, Body: "work from another chat",
		IdempotencyKey: "same", ExpiresUnixMs: time.Now().Add(exampleMessageLifetime).UnixMilli(),
	})
	if err != nil || sent.Outcome != msg.OutcomeSent {
		t.Fatal(sent, err)
	}
	page, err := second.Wait(b, right, msg.ViewBody, "", "", 0)
	if err != nil || len(page.Messages) == 0 {
		t.Fatal("wait", page, err)
	}
	if f.run.d.personTurns.held("native-agent", right, b) {
		t.Fatal("the person's start stayed after the turn read another chat's message")
	}
}
