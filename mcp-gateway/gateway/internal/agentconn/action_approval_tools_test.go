package agentconn

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	asks "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The production backend serves the approval tools for the chat of a host
// whose Panel manifest states each turn's start, as the plug hosts Claude;
// the runtime decides per approval.
func TestProductionBackendServesActionApprovalTools(t *testing.T) {
	previous := hosted.Load()
	hosted.Store(&hostedAgent{application: "oa-claude-integration", agent: agentValue{personTurn: true, statesTurnStart: true}})
	t.Cleanup(func() { hosted.Store(previous) })
	responder := &actionWakeResponder{approvals: []asks.AnswerableActionApproval{{ID: "approval-1", Asker: "opencode.exe", Context: "chat-1", Wake: true}}}
	b := &messagesBackend{application: "oa-claude-integration", instance: "owned", contextName: "chat-" + strings.Repeat("7", 48),
		responder: func(context.Context) (gateway.AsksResponder, error) { return responder, nil }}
	st, ct := mcp.NewInMemoryTransports()
	server := gateway.NewServer(b)
	go func() { _ = server.Run(t.Context(), st) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "approval-fixture", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	out, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: gateway.ToolToolsCall, Arguments: map[string]any{"tool": "oa_asks_list_action_approvals", "arguments": map[string]any{"limit": 8}}})
	if err != nil || out.IsError {
		t.Fatal("list refused", out, err)
	}
	text := out.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "approval-1") {
		t.Fatal(text)
	}
	// An app that may not answer approvals lists neither tool.
	asker := &messagesBackend{application: "oa-opencode-integration", instance: "owned", contextName: b.contextName,
		responder: b.responder}
	st2, ct2 := mcp.NewInMemoryTransports()
	go func() { _ = gateway.NewServer(asker).Run(t.Context(), st2) }()
	cs2, err := mcp.NewClient(&mcp.Implementation{Name: "asker-fixture", Version: "1"}, nil).Connect(t.Context(), ct2, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs2.Close()
	out, err = cs2.CallTool(t.Context(), &mcp.CallToolParams{Name: gateway.ToolToolsCall, Arguments: map[string]any{"tool": "oa_asks_list_action_approvals", "arguments": map[string]any{"limit": 8}}})
	if err == nil && !out.IsError {
		t.Fatal("an app that cannot answer served the approval list", out.Content)
	}
}
