package agentconn

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestSharedCodeNamesNoAgent reads the shared connection files and refuses an
// agent integration name in them. Per-agent files carry the agent's prefix,
// the agentsByBase line maps names to Agent values and main.go is the command
// line.
func TestSharedCodeNamesNoAgent(t *testing.T) {
	names := regexp.MustCompile(`"oa-(claude|codex|opencode)-integration"`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "main.go" ||
			regexp.MustCompile(`^(claude|codex|opencode|asks_launcher)_`).MatchString(file) {
			continue
		}
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for n, line := range strings.Split(string(text), "\n") {
			if names.MatchString(line) && !strings.Contains(line, "agentsByBase = map[string]Agent{") {
				t.Errorf("%s:%d names an agent integration; move the branch behind Agent", file, n+1)
			}
		}
	}
}

// TestAgentForMapsEachIntegration checks that the agent integration the core
// still serves has its Agent, and that plug-served integrations and a plain
// app have none.
func TestAgentForMapsEachIntegration(t *testing.T) {
	for _, app := range []string{"oa-codex-integration", "oa-opencode-integration"} {
		if agentFor(app) != nil {
			t.Errorf("%s is served by its plug, and the core keeps an Agent for it", app)
		}
	}
	for _, app := range []string{"oa-claude-integration"} {
		if agentFor(app) == nil {
			t.Errorf("%s has no Agent", app)
		}
	}
	if agentFor("app:plain") != nil {
		t.Error("a plain app has an Agent")
	}
}
