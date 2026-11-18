package main

import (
	"context"
	"sync"
	"testing"
	"time"
)

// TestRetitledChatReachesTheRosterAtOnce: an integration's notice that its
// chats changed makes the agent's next read refresh its snapshot inside the
// 60-second window, and without the notice the read keeps the snapshot.
func TestRetitledChatReachesTheRosterAtOnce(t *testing.T) {
	var mu sync.Mutex
	title := "A"
	clock := time.Unix(1_000_000, 0)
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	fetch := func(context.Context, string) ([]applicationAttachSession, error) {
		mu.Lock()
		defer mu.Unlock()
		return []applicationAttachSession{{Chat: "chat-1", Title: title}}, nil
	}
	m := newMessageDiscovery(t.Context(), fetch, now)
	read := func() string {
		if !m.warm(t.Context(), []string{"agent"}) {
			t.Fatal("the read outlived its context")
		}
		got := m.current("agent")
		if len(got) != 1 {
			t.Fatalf("roster %+v", got)
		}
		return got[0].Title
	}
	if got := read(); got != "A" {
		t.Fatalf("first read %q", got)
	}
	mu.Lock()
	title, clock = "B", clock.Add(messageDiscoveryForceGap)
	mu.Unlock()
	if got := read(); got != "A" {
		t.Fatalf("without a notice the read refreshed early: %q", got)
	}
	m.changed("agent")
	if got := read(); got != "B" {
		t.Fatalf("after the notice the roster reads %q, want B", got)
	}
}
