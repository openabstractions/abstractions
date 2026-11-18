package product

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
)

func TestAgentConnectionTitlesComeFromTheIntegrationCatalogue(t *testing.T) {
	var names []string
	for _, e := range integrations.All() {
		names = append(names, e.Name)
		if got := AgentConnectionTitle(e.Name); got != e.Title {
			t.Errorf("AgentConnectionTitle(%q) = %q, catalogue title %q", e.Name, got, e.Title)
		}
	}
	if len(names) == 0 {
		t.Fatal("the compiled integration catalogue has no entries")
	}
	if got := AgentConnectionParties(); !slices.Equal(got, names) {
		t.Errorf("AgentConnectionParties() = %v, catalogue %v", got, names)
	}
	if got := AgentConnectionTitle("not-in-the-catalogue"); got != "" {
		t.Errorf("a name outside the catalogue has title %q", got)
	}
}

// A helper is served while its image stands in an integrations folder; a
// name with no image there, a folder in its place or a path is not.
func TestAgentHelperServedReadsTheIntegrationsFolder(t *testing.T) {
	root := t.TempDir()
	saved := plug.IntegrationRoots
	plug.IntegrationRoots = func() []string { return []string{"", root} }
	t.Cleanup(func() { plug.IntegrationRoots = saved })
	file := "fixture-helper"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	if err := os.MkdirAll(filepath.Join(root, "fixture-helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "fixture-helper", file), []byte("image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "folder-helper", "folder-helper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "folder-helper", "folder-helper.exe"), 0o755); err != nil {
		t.Fatal(err)
	}
	for base, want := range map[string]bool{"fixture-helper": true, "absent-helper": false, "folder-helper": false, "": false, "../fixture-helper": false} {
		if got := AgentHelperServed(base); got != want {
			t.Errorf("AgentHelperServed(%q) = %v, want %v", base, got, want)
		}
	}
}
