package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The owner's PC, 0.8.1: every Send, listing and same-app check read every
// chat binding record from disk (160 files). The store reads the records
// once and holds them until it writes a chat binding record itself; a write
// makes the next read list the folder again.
func TestMessagesRetainedChatsReadOnceUntilWrite(t *testing.T) {
	f := messagesObserveFixture(t)
	messagesTypedChatAt(t, f, f.reader, "native-agent", "held-a", "First", "source-h1")
	rows, err := f.store.retainedChats(f.run.ctx, f.self.Account, f.selfProgram)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	records, err := filepath.Glob(filepath.Join(f.store.dir, "sequences", "chat-*.json"))
	if err != nil || len(records) != 1 {
		t.Fatal(records, err)
	}
	// A record changed behind the store is not read again while the held
	// copy is current.
	if err := os.WriteFile(records[0], []byte("{damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if again, err := f.store.retainedChats(f.run.ctx, f.self.Account, f.selfProgram); err != nil || len(again) != 1 || again[0].Context != rows[0].Context {
		t.Fatal("the held records were read from disk again", again, err)
	}
	// The store's own write of a chat binding record makes the next read
	// list the folder again, and it reads the damaged record.
	messagesTypedChatAt(t, f, f.reader, "native-agent", "held-b", "Second", "source-h2")
	if _, err := f.store.retainedChats(f.run.ctx, f.self.Account, f.selfProgram); err == nil {
		t.Fatal("a write did not refresh the held records")
	}
}
