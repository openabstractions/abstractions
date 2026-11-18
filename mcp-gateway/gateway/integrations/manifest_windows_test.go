package integrations

import (
	"io/fs"
	"path/filepath"
	"testing"
)

// The Windows name rule is the host's: identity.SamePathName compares as
// Windows does only on Windows, and the runtime asks for a label by the
// host's system (agentconn's agent_mcp.go), so a Windows helper name in
// another case is read on Windows alone.
func TestAWindowsHelperNameInAnotherCaseKeepsItsLabel(t *testing.T) {
	claude := testManifest("claude")
	read := func(path string) ([]byte, error) {
		if filepath.Base(path) == "oa-claude-integration.panel-manifest.json" {
			return claude, nil
		}
		return nil, fs.ErrNotExist
	}
	dir := filepath.Join("x", "agent-integrations")
	if got := helperLabel(filepath.Join(dir, "OA-CLAUDE-INTEGRATION.EXE"), "windows", read); got != "oa-claude-integration" {
		t.Fatalf("Windows name rule: label %q", got)
	}
}
