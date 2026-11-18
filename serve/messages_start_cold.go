package main

import (
	"context"
	"strings"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func messageCanonicalChatContext(value string) bool { return strings.HasPrefix(value, "chat-") }

// retainedChatInbox lists a retained chat. A message waits there until the
// receiver's integration wakes the chat or the person opens it.
func retainedChatInbox(application string, chat messageChatBindingRecord) msg.Inbox {
	inbox := msg.Inbox{Program: "app:" + application, Context: chat.Context, ChatTitle: chat.Title, Status: "Retained conversation", LastSeenUnixMs: chat.LastSeenUnixMs, Revision: messageDigest(chat.Context + "\x00" + chat.Title), Watching: true, Reach: new(msg.InboxReachQueued)}
	if chat.Archived {
		inbox.Status = "Archived conversation"
		inbox.Watching = false
		inbox.Reach = nil
		inbox.Revision = messageDigest(chat.Context + "\x00" + chat.Title + "\x00archived")
		return inbox
	}
	return inbox
}

// wakeChat is the chat behind canonical as this store keeps it, for an
// integration's wake: its ID and title, and its launch while the chat's
// folder still has the file identity recorded with it.
func (s *messageStore) wakeChat(ctx context.Context, account, program, canonical string) (*msg.ChatBinding, error) {
	rows, err := s.retainedChats(ctx, account, program)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		if row.Context != canonical || row.Archived || row.LauncherBox != "" || row.Chat == "" {
			continue
		}
		chat := &msg.ChatBinding{ChatID: row.Chat, ChatTitle: row.Title}
		if launch, err := row.currentLaunch(); err == nil {
			chat.Launch = launch
		}
		return chat, nil
	}
	return nil, errMessageStartIneligible
}
