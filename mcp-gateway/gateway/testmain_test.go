package gateway

import (
	"context"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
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
		"lemonade-image": "Lemonade"}[provider]
	return title, ok
}

func (testEngines) EngineInstallerTitle(engine string) (string, bool) {
	title, ok := map[string]string{"lemonade": "Lemonade Image", testPictureEngine: "Diffusers Image"}[engine]
	return title, ok
}

func (testEngines) PictureEngineMissing(string) bool { return false }

func (testEngines) PictureSetupModel(context.Context) (name, title, engine string, ok bool) {
	return "z-image-turbo", "Z-Image-Turbo", testPictureEngine, true
}

func (testEngines) PictureSetupNeeds(context.Context) (int64, int64) { return 32 << 30, 33 << 30 }

// testVideoSetup reports whether the host offers LTX-2.5: where its reviewed
// engine runs, Windows x64.
var testVideoSetup = runtime.GOOS == "windows" && runtime.GOARCH == "amd64"

// testVideoDownload is LTX-2.5's download as the host reports it.
const testVideoDownload = 41_461_183_934

func (testEngines) VideoSetupModel() (name, title string, ok bool) {
	return "ltx-2.5", "LTX-2.5", testVideoSetup
}

func (testEngines) VideoSetupNeeds() (int64, int64, []PresetTime) {
	return testVideoDownload, 53 << 30, []PresetTime{{Size: "512x512", Frames: 25, Seconds: 160}, {Size: "1280x704", Frames: 121, Seconds: 903}}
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
