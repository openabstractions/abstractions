package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// Chats to choose from list the open ones first, then the most recently
// exchanged, then the most recently used.
func TestMessageChoicesListOpenThenRecentChats(t *testing.T) {
	open, archived := msg.InboxReachOpen, msg.InboxReachQueued
	rows := []msg.Inbox{
		{Context: "old", Reach: &archived, LastSeenUnixMs: 1},
		{Context: "used", Reach: &archived, LastSeenUnixMs: 50},
		{Context: "exchanged", Reach: &archived, LastExchangedUnixMs: 10, LastSeenUnixMs: 2},
		{Context: "open-quiet", Reach: &open, LastSeenUnixMs: 3},
		{Context: "open-busy", Reach: &open, LastExchangedUnixMs: 5, LastSeenUnixMs: 4},
	}
	messageChoiceOrder(rows, true)
	want := []string{"open-busy", "open-quiet", "exchanged", "used", "old"}
	for i, row := range rows {
		if row.Context != want[i] {
			t.Fatalf("choice %d is %s, want %s", i, row.Context, want[i])
		}
	}
}
