package agentconn

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestRefusedChatStartIsNotRepeatedAtTheRuntime: once the runtime refuses
// the chat's inbox, repeated oa_chat_start calls answer refused and reach
// the runtime again only after a runtime change.
func TestRefusedChatStartIsNotRepeatedAtTheRuntime(t *testing.T) {
	runtime, _, session, ctx, stop := serveStartHost(t, metaHost{})
	defer stop()
	runtime.set(func(r *chaosRuntime) { r.forbid = true })
	before := runtime.opens.Load()
	refused := 0
	for i := 0; i < 50; i++ {
		params := &mcp.CallToolParams{Name: ToolChatStart, Arguments: map[string]any{}}
		params.SetMeta(map[string]any{"example/chat": "chat-1"})
		out, err := session.CallTool(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		text := out.Content[0].(*mcp.TextContent).Text
		if strings.Contains(text, `"observed"`) {
			t.Fatalf("a refused runtime opened the chat: %s", text)
		}
		if strings.Contains(text, `"refused"`) {
			refused++
		}
	}
	if opens := runtime.opens.Load() - before; opens > 4 {
		t.Fatalf("50 refused starts made %d inbox opens at the runtime", opens)
	}
	if refused != 50 {
		t.Fatalf("%d of 50 refused starts answered refused", refused)
	}
}
