//go:build windows || darwin || linux

package setup

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// installedHelperFixture places a helper image and the manifest its package
// installs beside it, as an integration package does, and returns the image.
func installedHelperFixture(t *testing.T, party AgentParty, manifest []byte) string {
	t.Helper()
	base := integrations.HelperOf(string(party))
	dir := filepath.Join(t.TempDir(), base)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, base)
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	if err := os.WriteFile(program, []byte("image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if manifest != nil {
		if err := os.WriteFile(filepath.Join(dir, integrations.ManifestFile(base)), manifest, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return program
}

// Setup writes beside the helper copy the manifest the integration's own
// package installed, through cas, which stages a fresh file and follows no
// link: a second name planted at the old fixed staging name leaves the file
// it names unchanged.
func TestAgentManifestWriteFollowsNoLink(t *testing.T) {
	want := []byte(`{"name":"oa-claude-integration"}`)
	source := installedHelperFixture(t, AgentClaude, want)
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, integrations.ManifestFile(integrations.HelperOf(string(AgentClaude))))
	if err := os.Link(outside, target+".tmp"); err != nil {
		t.Skipf("no second name: %v", err)
	}
	writeAgentManifest(source, root, AgentClaude)
	if got, _ := os.ReadFile(outside); string(got) != "keep" {
		t.Fatalf("the write followed a link: outside reads %q", got)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("installed manifest not written: %q %v", got, err)
	}
}

// An installed helper without a manifest beside it leaves the copy's prior
// manifest in place.
func TestAgentManifestMissingKeepsThePriorOne(t *testing.T) {
	source := installedHelperFixture(t, AgentCodex, nil)
	root := t.TempDir()
	target := filepath.Join(root, integrations.ManifestFile(integrations.HelperOf(string(AgentCodex))))
	if err := os.WriteFile(target, []byte("prior"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeAgentManifest(source, root, AgentCodex)
	if got, _ := os.ReadFile(target); string(got) != "prior" {
		t.Fatalf("the prior manifest changed: %q", got)
	}
}
