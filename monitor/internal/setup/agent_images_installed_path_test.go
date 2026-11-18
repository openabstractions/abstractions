package setup

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The installed helper is in the folder its MSI names after the helper:
// integrations\oa-claude-integration\oa-claude-integration.exe.
func TestInstalledAgentImagePathIsTheMSIFolder(t *testing.T) {
	root := filepath.Join(t.TempDir(), "integrations")
	previous, previousUser := installedIntegrationsFolder, installedUserIntegrationsFolder
	installedIntegrationsFolder = func() string { return root }
	installedUserIntegrationsFolder = func() string { return "" }
	t.Cleanup(func() { installedIntegrationsFolder, installedUserIntegrationsFolder = previous, previousUser })
	path, ok := InstalledAgentImagePath(AgentClaude)
	want := filepath.Join(root, "oa-claude-integration", "oa-claude-integration")
	if runtime.GOOS == "windows" {
		want += ".exe"
	}
	if !ok || path != want {
		t.Fatalf("path %q, want %q", path, want)
	}
}

// Without an installed helper, the error says where it looked, or that this
// system has no per-machine integrations folder.
func TestHoldInstalledAgentImageNamesWhatIsMissing(t *testing.T) {
	previous, previousUser := installedIntegrationsFolder, installedUserIntegrationsFolder
	installedUserIntegrationsFolder = func() string { return "" }
	t.Cleanup(func() { installedIntegrationsFolder, installedUserIntegrationsFolder = previous, previousUser })
	root := filepath.Join(t.TempDir(), "integrations")
	for _, tc := range []struct{ root, want string }{
		{"", "no per-machine integrations folder"},
		{root, filepath.Join(root, "oa-claude-integration")},
	} {
		installedIntegrationsFolder = func() string { return tc.root }
		image, err := HoldInstalledAgentImage(t.Context(), AgentClaude)
		if image != nil || !errors.Is(err, ErrNoInstalledAgentImage) || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("root %q: image %v, error %v", tc.root, image, err)
		}
	}
}
