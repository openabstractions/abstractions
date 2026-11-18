package gateway

import (
	"os"
	"strings"
	"testing"

	torch "github.com/openabstractions/abstraction-provider-pytorch/go/torch"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/personfolders"
)

// TestMain runs this package's tests with the person's per-user folders
// inside a temporary folder (personfolders.Main) and a host's engine facts.
func TestMain(m *testing.M) {
	UseEngineFacts(testEngines{})
	os.Exit(personfolders.Main(m))
}

// testEngines are a host's engine facts as the core host ships them.
type testEngines struct{}

const testPictureEngine = "pytorch"

func (testEngines) EngineTitle(provider string) (string, bool) {
	title, ok := map[string]string{"modelhost": "llama.cpp", "pytorch-image": "Diffusers", testPictureEngine: "Diffusers",
		"lemonade-image": "Lemonade", "thenoise-image": "TheNoise"}[provider]
	return title, ok
}

func (testEngines) EngineInstallerTitle(engine string) (string, bool) {
	title, ok := map[string]string{"lemonade": "Lemonade Image", testPictureEngine: "Diffusers Image"}[engine]
	return title, ok
}

func (testEngines) PictureEngineMissing(string) bool { return false }

func (testEngines) PictureSetupModel() (name, title, engine string, ok bool) {
	return torch.ZImageTurboTorch.Name, "Z-Image-Turbo", testPictureEngine, true
}

// testAgents are a host's agent names as the core host ships them.
type testAgents struct{}

func (testAgents) AgentTitles() []string { return []string{"Claude", "Codex", "OpenCode"} }

func (testAgents) AgentReceiver(label string) string {
	switch strings.TrimSpace(label) {
	case "Claude", "claude", "Claude Code", "claude code":
		return "oa-claude-integration"
	case "Codex", "codex":
		return "oa-codex-integration"
	case "OpenCode", "opencode":
		return "oa-opencode-integration"
	}
	return label
}

func (a testAgents) AgentTitle(app string) (string, bool) {
	for _, title := range a.AgentTitles() {
		if a.AgentReceiver(title) == app {
			return title, true
		}
	}
	return "", false
}
