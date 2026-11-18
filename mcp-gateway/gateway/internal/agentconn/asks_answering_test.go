package agentconn

import (
	"fmt"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// MCPG-A7: a helper that holds no launcher (here, one the test composes
// without its native start), through the production server composition over stdio, lists no
// answering tool and refuses each call with the ruling's sentence, and it
// still lists every Messages and Asks read tool.
func TestHelperWithoutALauncherRefusesAsksAnswering(t *testing.T) {
	shortenAgentTiming(t)
	for i, application := range []string{"oa-claude-integration", "oa-codex-integration", "oa-opencode-integration"} {
		t.Run(application, func(t *testing.T) {
			h := startChaosHelper(t, newChaosRuntime(), new(chaosQueue), i, application, fmt.Sprintf("ses_asks_%d", i))
			listed, err := gateway.DiscloseAll(t.Context(), h.session)
			if err != nil {
				t.Fatal(err)
			}
			names := map[string]bool{}
			for _, tool := range listed {
				names[tool.Name] = true
			}
			for _, name := range gateway.AsksAnsweringToolNames() {
				if names[name] {
					t.Fatal("helper lists", name)
				}
				out, err := h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"id": "q", "option": "allow"}})
				if err != nil || !out.IsError || len(out.Content) != 1 || out.Content[0].(*mcp.TextContent).Text != gateway.AsksAnsweringRefusal {
					t.Fatal(name, out, err)
				}
			}
			for _, name := range append(gateway.MessagesReceiverToolNames(), gateway.AsksToolNames()...) {
				if !names[name] {
					t.Fatal("helper lost", name)
				}
			}
		})
	}
}

func TestConnectorGatewayKeepsAsksToolsHiddenWithLauncherBinding(t *testing.T) {
	b := &messagesBackend{Backend: &replyOnlyOA{}, asksAnswering: true, replyOnly: new(gateway.ReplyOnlyTurn)}
	session := replyOnlyServer(t, t.Context(), b)
	listed, err := gateway.DiscloseAll(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range gateway.AsksAnsweringToolNames() {
		for _, tool := range listed {
			if tool.Name == name {
				t.Fatal("gateway lists", name)
			}
		}
	}
	for _, marked := range []bool{false, true} {
		if marked {
			b.replyOnly.Begin([]string{"peer-app"})
		}
		for _, name := range gateway.AsksAnsweringToolNames() {
			out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
			if err != nil || !out.IsError || toolText(out) != gateway.AsksAnsweringRefusal {
				t.Fatal(marked, name, out, err)
			}
		}
	}
}
