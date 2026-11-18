package gateway

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMessagesWatchTakesADayLongWaitThroughTheSchema: oa_messages_watch
// accepts wait_ms up to a day through its MCP schema and hands the backend
// the whole wait.
func TestMessagesWatchTakesADayLongWaitThroughTheSchema(t *testing.T) {
	b := &watchFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}}
	_, session := connected(t, b, "untrusted-client-name", "2026-07-28")
	out, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "oa_messages_watch", Arguments: map[string]any{"wait_ms": maxWatchWaitMs, "revision": "w1.prior"}})
	if err != nil || out.IsError || b.calls != 1 || b.input.WaitMs != maxWatchWaitMs || b.input.Revision != "w1.prior" {
		t.Fatal(out, err, b.input)
	}
}
