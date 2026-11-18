package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// Where starts are limited to existing chats, a question to any other
// context, the recipe's own included, starts nothing and asks nothing.
func TestMessagesChatsOnlyNeverStartsANewSession(t *testing.T) {
	h, key, r, calls, _ := messagesStartProgressFixture(t)
	h.directory.messageStartChatsOnly = true
	asked := 0
	h.messageRights.firstUse = func(context.Context, rights.Subject, func() asks.Publisher, string, string) string {
		asked++
		return "pending"
	}
	if err := h.progressMessageStartSettled(t.Context(), key, r); err != nil {
		t.Fatal(err)
	}
	if stored, err := h.messages.readRecord(t.Context(), key); err != nil || stored.Start != nil || asked != 0 || calls.Load() != 0 {
		t.Fatal("chats-only start ran for the recipe's own context", stored, asked, calls.Load(), err)
	}
}

// A retained chat lists as queued: a message waits there until the
// receiver's integration wakes the chat or the person opens it.
func TestRetainedChatInboxReach(t *testing.T) {
	folder := t.TempDir()
	launch := &msg.ChatLaunch{Session: retainedChatSession, Cwd: folder, Origin: msg.ChatOriginDesktop, Mode: msg.ChatModePlan}
	key, err := messageChatLaunchKey(launch.Session, launch)
	if err != nil {
		t.Fatal(err)
	}
	launched := messageChatBindingRecord{Context: "chat-launched", Chat: launch.Session, Launch: launch, CwdKey: key}
	unlaunched := messageChatBindingRecord{Context: "chat-other", Chat: "019a6c1e-2b3d-7e4f-8a5b-6c7d8e9f0a1b", Title: "Other chat"}
	for _, chat := range []messageChatBindingRecord{launched, unlaunched} {
		inbox := retainedChatInbox("receiver", chat)
		if *inbox.Reach != msg.InboxReachQueued || inbox.Context != chat.Context || inbox.ChatTitle != chat.Title {
			t.Fatal(chat.Context, inbox)
		}
	}
}

// A discovered session lists as a queued chat named by its folder.
func TestDiscoveredChatQueues(t *testing.T) {
	work := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(work, 0o700); err != nil {
		t.Fatal(err)
	}
	s := discoveredSessionFixture(t, applicationAttachSession{Context: "chat-discovered", Chat: "11111111-1111-4111-8111-111111111111", Cwd: work, Updated: 120000, Mode: "default", Origin: "cli"})
	if inbox := discoveredChatInbox("receiver", s); *inbox.Reach != msg.InboxReachQueued || inbox.Status != "Not open in work" || inbox.ChatTitle != "work" {
		t.Fatal(inbox)
	}
}
