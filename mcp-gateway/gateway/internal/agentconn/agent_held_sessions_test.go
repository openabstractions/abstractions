package agentconn

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// OA's held sessions decide which sessions are never offered for attach. A
// state folder not made yet holds none; an unreadable folder or custody
// record refuses with its cause.
func TestAgentHeldSessionsRefusesUnreadableCustody(t *testing.T) {
	ctx := context.Background()
	missing := filepath.Join(t.TempDir(), "absent")
	if held, err := agentHeldSessions(ctx, missing); err != nil || len(held) != 0 {
		t.Fatalf("missing state folder: %v %v", held, err)
	}
	notFolder := filepath.Join(t.TempDir(), "state")
	if err := os.WriteFile(notFolder, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := agentHeldSessions(ctx, notFolder); err == nil {
		t.Fatal("an unreadable state folder listed no held sessions")
	}
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "claude-session-broken.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := agentHeldSessions(ctx, state); err == nil {
		t.Fatal("an unreadable custody record was skipped")
	}
}
