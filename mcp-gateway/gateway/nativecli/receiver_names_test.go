package nativecli

import (
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"strings"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

func TestAgentReceiverName(t *testing.T) {
	for label, want := range map[string]string{
		"Claude": "oa-claude-integration", "claude": "oa-claude-integration", "Claude Code": "oa-claude-integration", " claude code ": "oa-claude-integration",
		"Codex": "oa-codex-integration", "codex": "oa-codex-integration",
		"OpenCode": "oa-opencode-integration", "opencode": "oa-opencode-integration",
		"oa-opencode-integration": "oa-opencode-integration", "native-agent": "native-agent", "CLAUDE": "CLAUDE", "": "",
	} {
		if got := integrations.ReceiverOf(label); got != want {
			t.Errorf("integrations.ReceiverOf(%q) = %q, want %q", label, got, want)
		}
	}
}

// The roster lent to the gateway library names receivers as the gateway
// passes them: app:<word>, the word unchanged; titles in routing order.
func TestAgentsAsGatewayNames(t *testing.T) {
	for label, want := range map[string]string{"Claude": "app:Claude", "Claude Code": "app:Claude Code", "Codex": "app:Codex", " OpenCode ": "app:OpenCode", "app:custom": "app:custom", "custom": "app:custom"} {
		if got := gateway.ReceiverResource(integrations.Names{}, label); got != want {
			t.Error(label, got, want)
		}
	}
	if got := strings.Join(integrations.Names{}.AgentTitles(), ","); got != "Claude,Codex,OpenCode" {
		t.Error(got)
	}
	if got := gateway.AgentTitle(integrations.Names{}, "app:oa-codex-integration"); got != "Codex" {
		t.Error(got)
	}
}
