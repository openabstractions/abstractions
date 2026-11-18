package agentconn

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A resumed, forked or compacted chat names its predecessor only through the
// host's own session record: Claude's derived-from line, newest continuing
// entry, or Codex's forked_from_id on a top-level thread. Launched and
// cleared sessions, workers and a missing record name none.
func TestChatPredecessorReadFromHostSessionRecord(t *testing.T) {
	const own, parent, ancestor, launched = "bee7abd8-c5c6-4fee-9faa-e95834a39c62", "b259f079-b177-4c1e-a701-b3c6cb1cbd90",
		"4b597d1e-8d11-4479-9d20-4d914109e461", "0f0e0d0c-0b0a-4908-8706-050403020100"
	dir := t.TempDir()
	write := func(name string, sessions ...[2]string) string {
		t.Helper()
		var list []map[string]string
		for _, s := range sessions {
			list = append(list, map[string]string{"type": "claude_code_session", "id": s[0], "via": s[1]})
		}
		line, _ := json.Marshal(map[string]any{"type": "derived-from", "v": 1, "sessionId": own, "sessions": list})
		path := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(path, append(append([]byte("{\"type\":\"queue-operation\"}\n"), line...), '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	resumed := write("resumed", [2]string{ancestor, "resume"}, [2]string{ancestor, "launch"}, [2]string{parent, "fork"}, [2]string{parent, "launch"}, [2]string{own, "compact"})
	if got := claudeTranscriptPredecessor(resumed, own); got != parent {
		t.Fatal("resumed Claude chat did not name its newest predecessor", got)
	}
	if got := claudeTranscriptPredecessor(write("launched", [2]string{launched, "launch"}, [2]string{launched, "clear"}, [2]string{own, "compact"}), own); got != "" {
		t.Fatal("a launched or cleared Claude session named a predecessor", got)
	}
	if got := claudeTranscriptPredecessor(resumed, parent); got != "" {
		t.Fatal("another session's derived-from line was read as this one's", got)
	}

	home := t.TempDir()
	writeCodexSessionRecord(t, home, codexMainThreadV7, map[string]any{"source": "vscode", "session_id": codexMainThreadV7, "forked_from_id": parent})
	writeCodexSessionRecord(t, home, codexWorkerThreadV7, codexWorkerPayload(codexMainThreadV7))
	if got := codexRolloutPredecessor(home, codexMainThreadV7); got != parent {
		t.Fatal("forked Codex thread did not name its parent", got)
	}
	if got := codexRolloutPredecessor(home, codexWorkerThreadV7); got != "" {
		t.Fatal("a Codex worker named a predecessor", got)
	}
}
