//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The check opens a chat with the start call the placed host piece names,
// and with the call the helper lists, saying so, when none is placed.
func TestPlacedStartToolReadsTheHostPiece(t *testing.T) {
	root := t.TempDir()
	older := []string{"oa_claude_session_end", "oa_claude_session_start", "oa_messages_send"}
	if tool, from := startToolIn(root, nil); tool != "oa_chat_start" || !strings.Contains(from, "no placed host piece") {
		t.Fatalf("an empty folder gave %s (%s)", tool, from)
	}
	if tool, from := startToolIn(root, older); tool != "oa_claude_session_start" {
		t.Fatalf("an older helper's list gave %s (%s)", tool, from)
	}
	if tool, from := startToolIn(root, append(older, "oa_chat_start")); tool != "oa_chat_start" {
		t.Fatalf("a list with the generic call gave %s (%s)", tool, from)
	}
	hooks := filepath.Join(root, "plugin", "hooks")
	if err := os.MkdirAll(hooks, 0o700); err != nil {
		t.Fatal(err)
	}
	piece := filepath.Join(hooks, "register.js")
	if err := os.WriteFile(piece, []byte("const sessionStartTool = 'oa_claude_session_start';\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if tool, from := startToolIn(root, []string{"oa_chat_start"}); tool != "oa_claude_session_start" || from != piece {
		t.Fatalf("the placed piece gave %s (%s)", tool, from)
	}
}
