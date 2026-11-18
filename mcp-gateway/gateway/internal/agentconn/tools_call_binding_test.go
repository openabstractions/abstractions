package agentconn

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The relay records a binding tool's call by its name, so each one answers
// only a direct call.
func TestToolsCallRefusesTheRelayBindingTools(t *testing.T) {
	runtime := newChaosRuntime()
	backend, err := bindMessagesBackendStatus(new(chaosBackend), "oa-codex-integration", "", "native-00000000000000000000000000000078", func(context.Context) (nativeMessages, error) { return runtime, nil }, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := newGatewayServer(t.Context(), backend, false)
	if err != nil {
		t.Fatal(err)
	}
	// The host composition registers its own binding tools on the server.
	for start, end := range agentBindingTools {
		for _, name := range []string{start, end} {
			if name != "" {
				server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
					t.Errorf("%s ran through oa_tools_call", name)
					return &mcp.CallToolResult{}, nil
				})
			}
		}
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	for start, end := range agentBindingTools {
		for _, name := range []string{start, end} {
			if name == "" {
				continue
			}
			out, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: gateway.ToolToolsCall, Arguments: map[string]any{"tool": name}})
			if err != nil || !out.IsError || len(out.Content) != 1 || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, "Call "+name+" directly") {
				t.Fatalf("%s through oa_tools_call: %+v %v", name, out, err)
			}
		}
	}
}
