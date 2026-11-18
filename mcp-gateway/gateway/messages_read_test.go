package gateway

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type messageReadFixture struct {
	messageFixture
	got []MessagesWaitInput
}

func (b *messageReadFixture) MessagesWait(_ context.Context, in MessagesWaitInput) (wire.Page, error) {
	b.got = append(b.got, in)
	return wire.Page{Outcome: wire.OutcomePage, Cursor: "c", Messages: []wire.Message{}, Headers: []wire.Header{}}, nil
}

// oa_messages_read reaches the same backend read as oa_messages_wait, with
// its ticket and cursor and a zero wait, and the reply-only view lists it.
func TestMessagesReadIsAZeroWaitRead(t *testing.T) {
	b := &messageReadFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}}
	_, session := connected(t, b, "arbitrary-client", "2025-11-25")
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesRead, Arguments: map[string]any{"wake_ticket": "0000000a", "after": "prev"}})
	if err != nil || result.IsError {
		t.Fatal(result, err)
	}
	if len(b.got) != 1 || b.got[0] != (MessagesWaitInput{WakeTicket: "0000000a", After: "prev", WaitMs: 0}) {
		t.Fatal(b.got)
	}
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == ToolMessagesRead {
			if props, _ := tool.InputSchema.(map[string]any)["properties"].(map[string]any); props["wait_ms"] != nil {
				t.Fatal("oa_messages_read takes wait_ms", props)
			}
			return
		}
	}
	t.Fatal("oa_messages_read not listed")
}
