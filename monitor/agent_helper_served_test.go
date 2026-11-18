package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Tests run as if the installed core's integrations folder carried the
// Claude and OpenCode helpers, as on a computer with both installed.
func init() {
	agentHelperServed = func(base string) bool {
		return base == "oa-claude-integration" || base == "oa-opencode-integration"
	}
}

// The update batch's members are the integrations whose helper image an
// installer placed in an integrations folder, in catalogue order.
func TestTheUpdateBatchServesTheHelpersTheIntegrationsFolderCarries(t *testing.T) {
	root := t.TempDir()
	for _, e := range integrations.All() {
		if e.Name == "claude" {
			continue
		}
		base := integrations.HelperOf(e.Name)
		file := base
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		if err := os.MkdirAll(filepath.Join(root, base), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, base, file), []byte("helper"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	savedRoots, savedServed := plug.IntegrationRoots, agentHelperServed
	plug.IntegrationRoots = func() []string { return []string{root} }
	agentHelperServed = product.AgentHelperServed
	t.Cleanup(func() { plug.IntegrationRoots, agentHelperServed = savedRoots, savedServed })
	var got, want []string
	for _, p := range agentHelperParties() {
		got = append(got, string(p.party))
		if p.name == "" {
			t.Errorf("%s has no title", p.party)
		}
	}
	for _, e := range integrations.All() {
		if e.Name != "claude" {
			want = append(want, e.Name)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("members %v, want %v", got, want)
	}
}
