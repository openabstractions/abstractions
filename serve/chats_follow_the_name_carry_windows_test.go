package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// carryStore is a message store holding one chat of account under a former
// program, and the program it moves to.
func carryStore(t *testing.T) (*messageStore, string, string, string, messageChatBindingRecord) {
	t.Helper()
	store, err := openMessageStore(t.TempDir(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	account := "account-1"
	from := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "former.exe"))
	to := identity.NormalizeSubjectProgram(filepath.Join(t.TempDir(), "installed.exe"))
	row := messageChatBindingRecord{Profile: "messages-chat@1", Owner: store.ownerNonce, Account: account, Program: from, Chat: "chat-1"}
	row.Context = store.chatContextName(account, from, row.Chat)
	writeCarryFile(t, store.chatBindingPath(store.chatRecordKey(row)), row)
	return store, account, from, to, row
}

func writeCarryFile(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A chat whose replacement file cannot be read stays with its program: the
// replacement is the live row, and the chat carries once that file can be
// read.
func TestCarryPassesOverAChatWithAnUnreadableReplacement(t *testing.T) {
	store, account, from, to, row := carryStore(t)
	replacement := store.chatBindingPath("replacement-" + store.chatKey(account, from, row.Chat))
	if err := os.WriteFile(replacement, []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.carryChats(ctx, account, from, to); err != nil {
		t.Fatal(err)
	}
	if rows, err := carriedRows(t, store, account, to); err != nil || len(rows) != 0 {
		t.Fatalf("the chat carried without its live replacement: %v %v", rows, err)
	}
	live := row
	live.Context = nativecli.LegacyChatReplacement(row.Context)
	writeCarryFile(t, replacement, live)
	if err := store.carryChats(ctx, account, from, to); err != nil {
		t.Fatal(err)
	}
	rows, err := carriedRows(t, store, account, to)
	if err != nil || len(rows) != 1 || rows[0].Context != live.Context {
		t.Fatalf("the chat after its replacement can be read: %v %v", rows, err)
	}
}

// A former inbox whose cursor cannot be read is passed over with one log
// line: the carry of the app's other chats goes on, and the carry tries it
// again later.
func TestCarryPassesOverAnUnreadableFormerCursor(t *testing.T) {
	store, account, from, to, row := carryStore(t)
	present := row
	present.Program = to
	present.Context = store.chatContextName(account, to, row.Chat)
	writeCarryFile(t, store.chatBindingPath(store.chatKey(account, to, row.Chat)), present)
	cursor := store.deliveryPath(account, from, row.Context)
	if err := os.WriteFile(cursor, []byte("{damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	passed, err := store.carryRowsWhere(context.Background(), []messageChatBindingRecord{row}, account, from, to, nil)
	if err != nil {
		t.Fatalf("an unreadable former cursor fails the carry: %v", err)
	}
	if len(passed) != 1 || passed[0] != cursor {
		t.Fatalf("passed over %v, want the cursor %s", passed, cursor)
	}
}

// carriedRows lists account's chat rows under program, passing over files
// that cannot be read.
func carriedRows(t *testing.T, store *messageStore, account, program string) ([]messageChatBindingRecord, error) {
	t.Helper()
	all, _, err := store.carryRows(context.Background(), account)
	var rows []messageChatBindingRecord
	for _, row := range all {
		if identity.SameSubjectProgram(row.Program, program) {
			rows = append(rows, row)
		}
	}
	return rows, err
}
