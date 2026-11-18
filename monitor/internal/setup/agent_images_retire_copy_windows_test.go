package setup

import (
	"os"
	"path/filepath"
	"testing"
)

// The helper copy an earlier install left in agent-integrations stays while
// the enrollment names it and goes once the enrollment names the installed
// helper.
func TestRetireAgentCopyWaitsForTheEnrollmentToMove(t *testing.T) {
	root := t.TempDir()
	copyPath := filepath.Join(root, agentImageName(AgentClaude))
	if err := os.WriteFile(copyPath, []byte("helper"), 0o600); err != nil {
		t.Fatal(err)
	}
	if retireAgentCopy(t.Context(), root, AgentClaude, copyPath) {
		t.Fatal("the copy the enrollment names was retired")
	}
	if _, err := os.Stat(copyPath); err != nil {
		t.Fatalf("the enrolled copy is gone: %v", err)
	}
	installed := filepath.Join(t.TempDir(), "oa-claude-integration", agentImageName(AgentClaude))
	if !retireAgentCopy(t.Context(), root, AgentClaude, installed) {
		t.Fatal("the copy stayed after the installed helper took the enrollment")
	}
	if _, err := os.Stat(copyPath); !os.IsNotExist(err) {
		t.Fatalf("the copy is still there: %v", err)
	}
	if !retireAgentCopy(t.Context(), root, AgentClaude, installed) {
		t.Fatal("a copy already gone reads as kept")
	}
}
