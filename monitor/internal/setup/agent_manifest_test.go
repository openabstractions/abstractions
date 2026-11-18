//go:build windows || darwin || linux

package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// Setup writes the helper's manifest through cas, which stages a fresh file
// and follows no link: a second name planted at the old fixed staging name
// leaves the file it names unchanged.
func TestAgentManifestWriteFollowsNoLink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, integrations.ManifestFile(integrations.HelperOf(string(AgentClaude))))
	if err := os.Link(outside, target+".tmp"); err != nil {
		t.Skipf("no second name: %v", err)
	}
	writeAgentManifest(root, AgentClaude)
	if got, _ := os.ReadFile(outside); string(got) != "keep" {
		t.Fatalf("the write followed a link: outside reads %q", got)
	}
	want, _ := integrations.Manifest(string(AgentClaude))
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("manifest not written: %v", err)
	}
}
