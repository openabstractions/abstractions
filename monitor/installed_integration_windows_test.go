package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// OpenCode's Connect and its plugin's helper come from the admin
// integrations folder, as Claude's and Codex's do: without the installed
// helper both fail naming that path and make no per-account copy.
func TestOpenCodeConnectTakesTheInstalledHelper(t *testing.T) {
	path, ok := setup.InstalledAgentImagePath(setup.AgentParty("opencode"))
	if !ok || !strings.HasSuffix(path, `\integrations\oa-opencode-integration\oa-opencode-integration.exe`) {
		t.Fatalf("installed helper path %q", path)
	}
	if _, err := os.Lstat(path); err == nil {
		t.Skip("this machine has the OpenCode integration installed")
	}
	for name, prepare := range map[string]func() (installerIntegrationImage, error){
		"connect": func() (installerIntegrationImage, error) {
			return prepareInstalledAgentInstallerImage(t.Context(), setup.AgentParty("opencode"))
		},
		"plugin": func() (installerIntegrationImage, error) {
			return preparePhysicalIntegrationImage(t.Context(), setup.AgentParty("opencode"))
		},
	} {
		image, err := prepare()
		if err == nil {
			image.Close()
			t.Fatalf("%s: a helper outside the integrations folder was chosen: %s", name, image.Program())
		}
		if !errors.Is(err, setup.ErrNoInstalledAgentImage) || !strings.Contains(err.Error(), path) {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
