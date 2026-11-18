package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// A note sent through the messages service to a retained chat ends
// context_closed when that chat is retired behind its replacement, and a
// later send to the retired chat answers context_closed at once.
func TestMessagesSendToRetiredChatEndsContextClosed(t *testing.T) {
	f := messagesDiscoveryFixture(t)
	ctx := f.run.ctx
	owner := f.run.d.owner
	f.run.d.messageAttachSessions = func(context.Context, string) ([]applicationAttachSession, error) { return nil, nil }
	chat := &msg.ChatBinding{ChatID: "older-chat", ChatTitle: "Older chat"}
	original, err := f.store.contextForChat(ctx, owner, f.otherProgram, chat.ChatID, chat)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.reader.host.messageRights.policy.Set(f.self, ActionApplicationMessage, "app:other-agent", true); err != nil {
		t.Fatal(err)
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	note := func(key string) msg.SendResult {
		t.Helper()
		out, err := sender.Send(instance, "source", msg.SendRequest{To: "app:other-agent", Context: original, Kind: msg.KindNote, Body: "hello", IdempotencyKey: key, ExpiresUnixMs: time.Now().Add(messagesRetiredChatLater).UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	waiting := note("before-retirement")
	if waiting.Outcome != msg.OutcomeSent {
		t.Fatal(waiting)
	}
	keep := messageChatAdmission{Identity: strings.Repeat("ab", 24), KeptMs: time.Now().Add(messagesRetiredChatLater).UnixMilli()}
	if got, err := f.store.contextForAdmittedChat(ctx, owner, f.otherProgram, chat.ChatID, keep, chat); err != nil || got == original {
		t.Fatal("the chat was not retired behind its replacement", got, err)
	}
	record, _, err := f.store.readByID(ctx, waiting.MessageID)
	if err != nil || record == nil || record.Delivery == nil || record.Delivery.Reason != msg.UndeliveredReasonContextClosed {
		t.Fatalf("waiting note did not end context_closed: %+v %v", record, err)
	}
	if late := note("after-retirement"); late.Outcome != msg.OutcomeUnavailable || late.Reason != string(msg.UndeliveredReasonContextClosed) {
		t.Fatal("a send to the retired chat", late)
	}
}

// A sender still awaiting the person's permission learns nothing about a
// retired chat: its send answers what an unknown chat answers.
func TestMessagesHeldSendToRetiredChatHearsUnknown(t *testing.T) {
	f := messagesDiscoveryFixture(t)
	ctx := f.run.ctx
	owner := f.run.d.owner
	f.run.d.messageAttachSessions = func(context.Context, string) ([]applicationAttachSession, error) { return nil, nil }
	chat := &msg.ChatBinding{ChatID: "older-chat", ChatTitle: "Older chat"}
	original, err := f.store.contextForChat(ctx, owner, f.otherProgram, chat.ChatID, chat)
	if err != nil {
		t.Fatal(err)
	}
	keep := messageChatAdmission{Identity: strings.Repeat("ab", 24), KeptMs: time.Now().Add(messagesRetiredChatLater).UnixMilli()}
	if got, err := f.store.contextForAdmittedChat(ctx, owner, f.otherProgram, chat.ChatID, keep, chat); err != nil || got == original {
		t.Fatal("the chat was not retired behind its replacement", got, err)
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	out, err := sender.Send(instance, "source", msg.SendRequest{To: "app:other-agent", Context: original, Kind: msg.KindNote, Body: "hello", IdempotencyKey: "held", ExpiresUnixMs: time.Now().Add(messagesRetiredChatLater).UnixMilli()})
	if err != nil || out.Outcome != msg.OutcomeUnavailable || out.Reason != "session_unknown" {
		t.Fatal("a held sender learned of the retired chat", out, err)
	}
}

// messagesRetiredChatLater places the Keep after the chat's binding and a
// message's expiry after the test's end; it bounds no wait.
const messagesRetiredChatLater = time.Hour

// A held sender hears the same answer from a retired launcher chat as from
// one that never existed.
func TestMessagesHeldSendToRetiredLauncherChatHearsUnknown(t *testing.T) {
	f := messagesObserveFixtureNamed(t, messageRosterHelper, "oa-opencode-integration.exe", true)
	account, program := f.self.Account, f.otherProgram
	chats := []messageRetainedChat{{VendorChat: "retired", Title: "Retired"}}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, chats, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.store.reconcileLauncherRoster(f.run.ctx, account, program, launcherTestBox, nil, true); err != nil {
		t.Fatal(err)
	}
	if err := f.store.settleLauncherRetirements(f.run.ctx, account, program, launcherTestBox); err != nil {
		t.Fatal(err)
	}
	instance, sender := messagesStateOpen(t, f, f.reader, "native-agent", "source")
	var answers []msg.SendResult
	for i, chat := range []string{"retired", "never-existed"} {
		out, err := sender.Send(instance, "source", msg.SendRequest{To: "app:" + messageRosterHelper,
			Context: f.store.chatContextName(account, program, chat), Kind: msg.KindNote, Body: "hello",
			IdempotencyKey: fmt.Sprintf("held-%d", i), ExpiresUnixMs: f.now.Add(messagesRetiredChatLater).UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		answers = append(answers, out)
	}
	if answers[0].Outcome != msg.OutcomeUnavailable || answers[0].Reason != "session_unknown" ||
		answers[0].Outcome != answers[1].Outcome || answers[0].Reason != answers[1].Reason {
		t.Fatalf("retired and unknown launcher chats answer apart: %+v", answers)
	}
}
