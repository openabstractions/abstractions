package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// Callers that check an inbox at once after a chat binding changed share one
// listing of the store's chat records.
func TestInboxChecksShareOneListing(t *testing.T) {
	ctx := t.Context()
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	const account = "S-1-5-21-1-2-3-1001"
	program := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "agent.exe"))
	inbox, err := store.contextForChat(ctx, account, program, "chat-0", &msg.ChatBinding{ChatID: "chat-0", ChatTitle: "chat-0"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(store.chatBindingPath(store.chatKey(account, program, "chat-0")))
	if err != nil {
		t.Fatal(err)
	}
	// The other rows are copies of the first, each under its own chat.
	for i := 1; i < 2000; i++ {
		var row messageChatBindingRecord
		if err := json.Unmarshal(raw, &row); err != nil {
			t.Fatal(err)
		}
		row.Chat = fmt.Sprintf("chat-%d", i)
		row.Title = row.Chat
		row.Context = store.chatContextName(account, program, row.Chat)
		copied, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.chatBindingPath(store.chatKey(account, program, row.Chat)), copied, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store.forgetRetained()
	before := store.retainedScans.Load()
	start := make(chan struct{})
	var wg sync.WaitGroup
	failures := make(chan error, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if _, err := store.queueCandidates(ctx, account, program, inbox); err != nil {
				failures <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	if scans := store.retainedScans.Load() - before; scans != 1 {
		t.Fatalf("20 callers listed the chat records %d times, want once", scans)
	}
}
