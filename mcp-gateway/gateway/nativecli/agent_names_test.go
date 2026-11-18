package nativecli

import (
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionedAgentApplicationNamesRemainBoundedRouting(t *testing.T) {
	for _, base := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"} {
		leaf := base + "-" + strings.Repeat("a", 64)
		name := agentApplicationName(leaf, "darwin")
		if name != base+"-"+strings.Repeat("a", 32) || len(name) > 64 || agentApplicationBase(name, "darwin") != base {
			t.Fatal(name)
		}
		if err := appservice.ValidApplicationDescriptor(wire.ApplicationDescriptor{Name: name, Program: filepath.Join(t.TempDir(), leaf), Title: "Kept integration"}); err != nil {
			t.Fatal(err)
		}
		if agentApplicationName(leaf, "windows") != "" || agentApplicationBase(name, "windows") != "" {
			t.Fatal("Windows version namespace expanded")
		}
		for _, bad := range []string{leaf + "x", strings.ToUpper(leaf), base + "-" + strings.Repeat("a", 63), "foreign-" + leaf} {
			if agentApplicationName(bad, "darwin") != "" {
				t.Fatal(bad)
			}
		}
		for _, bad := range []string{name + "x", strings.ToUpper(name), base + "-" + strings.Repeat("a", 31), "foreign-" + name} {
			if agentApplicationBase(bad, "darwin") != "" {
				t.Fatal(bad)
			}
		}
	}
}

// One list names every connector: its routing labels and its title agree,
// so a Darwin versioned label titles as its base does.
func TestAgentTitleNamesEveryConnectorBase(t *testing.T) {
	want := map[string]string{"oa-claude-integration": "Claude", "oa-codex-integration": "Codex", "oa-opencode-integration": "OpenCode"}
	bases := integrations.Helpers()
	if len(bases) != len(want) {
		t.Fatalf("bases = %v", bases)
	}
	for _, base := range bases {
		if title, ok := integrations.TitleOf(base); !ok || title != want[base] {
			t.Fatalf("integrations.TitleOf(%s) = %q, %t", base, title, ok)
		}
		versioned := base + "-" + strings.Repeat("b", 32)
		if title, ok := integrations.TitleOf(agentApplicationBase(versioned, "darwin")); !ok || title != want[base] {
			t.Fatalf("AgentTitle of %s = %q, %t", versioned, title, ok)
		}
	}
	for _, other := range []string{"", "oa-claude", "app:oa-claude-integration", "Claude"} {
		if _, ok := integrations.TitleOf(other); ok {
			t.Fatalf("integrations.TitleOf(%q) titled a non-connector", other)
		}
	}
}

func TestAgentApplicationForPartyUsesOnlyTheConnectorRoster(t *testing.T) {
	for party, want := range map[string]string{
		"claude":                  "oa-claude-integration",
		"codex":                   "oa-codex-integration",
		"opencode":                "oa-opencode-integration",
		"":                        "",
		"OpenCode":                "",
		"oa-opencode-integration": "",
		"other":                   "",
	} {
		if got := integrations.HelperOf(party); got != want {
			t.Errorf("party %q: got %q, want %q", party, got, want)
		}
	}
}

func TestMovedAgentImageSentence(t *testing.T) {
	if got := MovedAgentImageSentence("OpenCode"); got != "Restart OpenCode to use the updated connector." {
		t.Fatal(got)
	}
}
