package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// sameAppDiscoveryFixture is a sender chat of native-agent launched in a
// project and a target chat of the same project that discovery finds only
// once it is warmed, as for a chat its host has not saved yet.
func sameAppDiscoveryFixture(t *testing.T, found bool) (*applicationsHost, messageActor, string, *atomic.Int32) {
	t.Helper()
	sameAppOn(t)
	f := messagesDiscoveryFixture(t)
	p, worktree, _ := discoveredFixtureProjects(t)
	owner := f.run.d.owner
	source := f.store.chatContextName(owner, f.selfProgram, "sender-chat")
	if _, err := f.store.contextForChat(f.run.ctx, owner, f.selfProgram, "sender-chat", &msg.ChatBinding{ChatID: "sender-chat", Launch: &msg.ChatLaunch{Session: "sender-chat", Origin: msg.ChatOriginCli, Cwd: p, Mode: msg.ChatModeDefault}}); err != nil {
		t.Fatal(err)
	}
	fresh := applicationAttachSession{Chat: "thread-fresh", Cwd: worktree, Folder: "fresh", Project: messageProject(worktree), Updated: time.Now().UnixMilli()}
	fresh.Context = f.store.chatContextName(owner, f.selfProgram, fresh.Chat)
	var warmed atomic.Int32
	f.run.d.messageAttachSessions = func(context.Context, string) ([]applicationAttachSession, error) {
		if found && warmed.Load() > 0 {
			return []applicationAttachSession{fresh}, nil
		}
		return nil, nil
	}
	f.run.d.messageAttachWarm = func(context.Context, []string) bool { warmed.Add(1); return true }
	actor := messageActor{Account: owner, Program: f.selfProgram, Application: "native-agent", Chat: &messageChatRoute{ReturnContext: source}}
	return f.reader.host, actor, fresh.Context, &warmed
}

// A same-app send to a chat discovery has not found yet waits for discovery
// within the caller's time and then reaches it.
func TestSameAppSendToANewOpenCodeChatWaitsForDiscovery(t *testing.T) {
	h, actor, target, warmed := sameAppDiscoveryFixture(t, true)
	if known, err := h.messageSameAppInProject(t.Context(), actor, actor.Program, target); known || err != nil {
		t.Fatal("the new chat was known before discovery")
	}
	if known, err := h.messageSameAppInProjectAfterDiscovery(t.Context(), actor, "native-agent", actor.Program, target); !known || err != nil || warmed.Load() != 1 {
		t.Fatalf("the send did not wait for discovery (warmed %d)", warmed.Load())
	}
}

// A chat whose project is still unknown after discovery is refused.
func TestSameAppSendToAChatStillUnknownAfterDiscovery(t *testing.T) {
	h, actor, target, warmed := sameAppDiscoveryFixture(t, false)
	if known, err := h.messageSameAppInProjectAfterDiscovery(t.Context(), actor, "native-agent", actor.Program, target); known || err != nil || warmed.Load() != 1 {
		t.Fatalf("a chat of unknown project was admitted (warmed %d)", warmed.Load())
	}
}

// A chat list that could not be read is an error of the send, never an
// unknown chat.
func TestSameAppSendWithAnUnreadChatListIsUnread(t *testing.T) {
	h, actor, target, _ := sameAppDiscoveryFixture(t, true)
	ended, end := context.WithCancel(t.Context())
	end()
	h.messages.chatsMu.Lock()
	h.messages.retainedRead = false
	h.messages.chatsMu.Unlock()
	if known, err := h.messageSameAppInProjectAfterDiscovery(ended, actor, "native-agent", actor.Program, target); known || err == nil {
		t.Fatalf("an unread chat list answered known %t, error %v", known, err)
	}
}
