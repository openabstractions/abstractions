//go:build windows

package main

import (
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A closed boxed chat is known and unretired: it sees the message at its next
// turn, so receiver_watching is true.
func TestBoxedLauncherExactClosedLocatorAcceptsThroughNativeSend(t *testing.T) {
	openCodeBoxPairing(t)
	f := messagesObserveFixtureNamed(t, messageRosterHelper, "oa-opencode-integration.exe")
	account, program := f.self.Account, f.otherProgram
	chats := []messageRetainedChat{{VendorChat: "never opened", Title: "Retained"}}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	name := f.store.chatContextName(account, program, chats[0].VendorChat)
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	request := msg.SendRequest{To: "app:" + messageRosterHelper, Context: name, Kind: msg.KindNote,
		Body: "exact closed locator", IdempotencyKey: "one", ExpiresUnixMs: f.now.Add(time.Hour).UnixMilli()}
	out, err := sender.Send(instance, "source", request)
	if err != nil || out.Outcome != msg.OutcomeSent || !out.ReceiverWatching || out.Reason != "receiver_closed" || out.ChatTitle != chats[0].Title {
		t.Fatal(out, err)
	}
	accepted := out
	chats[0].Title = "Current title for permitted senders"
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	out, err = sender.Send(instance, "source", request)
	if err != nil || out.Outcome != msg.OutcomeSent || out.MessageID != accepted.MessageID || out.ContextID != accepted.ContextID ||
		out.ChatTitle != chats[0].Title || out.Reason != "receiver_closed" {
		t.Fatalf("permitted replay: %+v %v", out, err)
	}

	// Exercise the canonical fallback when current authority cannot answer.
	// Construct only the host's observation owners needed by receipt projection.
	withoutAuthority := *f.reader
	withoutAuthority.host = &applicationsHost{directory: f.run.d, messages: f.store}
	fallback := withoutAuthority.projectSendReceipt(msg.SendResult{Outcome: msg.OutcomeSent, MessageID: accepted.MessageID, ContextID: accepted.ContextID})
	if fallback.Outcome != msg.OutcomeSent || fallback.MessageID != accepted.MessageID || fallback.ContextID != accepted.ContextID ||
		fallback.ChatTitle != "" || fallback.Reason != "" || fallback.ReceiverWatching {
		t.Fatalf("historical fallback disclosed current data: %+v", fallback)
	}
	if err := f.reader.host.messageRights.policy.Set(f.self, ActionApplicationMessage, request.To, false); err != nil {
		t.Fatal(err)
	}
	chats[0].Title = "Changed after permission was revoked"
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	out, err = sender.Send(instance, "source", request)
	if err != nil || out.Outcome != msg.OutcomeSent || out.MessageID != accepted.MessageID || out.ContextID != accepted.ContextID ||
		out.ChatTitle != "" || out.Reason != "" || out.ReceiverWatching {
		t.Fatalf("revoked replay disclosed current data: %+v %v", out, err)
	}
	if err := f.reader.host.messageRights.policy.Set(f.self, ActionApplicationMessage, request.To, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := f.store.settleLauncherRetirements(f.run.ctx, account, program, launcherTestBox); err != nil {
		t.Fatal(err)
	}
	request.IdempotencyKey = "two"
	out, err = sender.Send(instance, "source", request)
	if err != nil || out.Outcome != msg.OutcomeUnavailable || out.Reason != "receiver_gone" {
		t.Fatal(out, err)
	}
}
