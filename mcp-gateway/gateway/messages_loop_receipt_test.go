package gateway

import (
	"bytes"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

func TestMessagesToolsPresentConfiguredLoopRefusal(t *testing.T) {
	for _, test := range []struct {
		name, count string
		out         wire.SendResult
	}{
		{"6", "6", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "loop", LoopReplies: 6}},
		{"12", "12", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "loop", LoopReplies: 12}},
		{"24", "24", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "loop", LoopReplies: 24}},
		{"legacy runtime", "too many", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "loop"}},
		{"other wire count", "7", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "loop", LoopReplies: 7}},
		{"wire maximum", "1000", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "loop", LoopReplies: 1000}},
		{"ordinary refusal", "", wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "denied"}},
		{"Off", "", wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "accepted"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "target", Kind: "note",
				Body: "hello", IdempotencyKey: "key", ExpiresUnixMs: 2000}
			b := &messageCorpusFixture{
				messageFixture: messageFixture{Backend: &fixtureBackend{}},
				prepared:       prepared,
				result:         test.out,
			}
			_, session := connected(t, b, "arbitrary-client", "2025-11-25")
			for _, call := range []mcp.CallToolParams{
				{Name: ToolMessagesSend, Arguments: prepared},
				{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Claude", "body": "hello"}},
				{Name: ToolMessagesReply, Arguments: map[string]any{"message_id": "7", "body": "hello"}},
			} {
				result, err := session.CallTool(t.Context(), &call)
				if err != nil || result.IsError || len(result.Content) == 0 {
					t.Fatal(call.Name, result, err)
				}
				first, ok := result.Content[0].(*mcp.TextContent)
				if !ok {
					t.Fatalf("%s returned no typed receipt: %+v", call.Name, result.Content)
				}
				raw := []byte(first.Text)
				receipt, err := wire.DecodeSendResult(raw)
				if err != nil || receipt.Outcome != test.out.Outcome || receipt.Reason != test.out.Reason ||
					receipt.LoopReplies != test.out.LoopReplies ||
					bytes.Contains(raw, []byte(`"loop_replies"`)) != (test.out.LoopReplies != 0) {
					t.Fatal(call.Name, receipt, err)
				}
				if test.count == "" {
					// A sent message also says when its chat reads it, and a
					// refused send names its cause.
					want := 1
					if call.Name == ToolMessagesSend && (test.out.Outcome == wire.OutcomeSent || test.out.Outcome == wire.OutcomeForbidden) {
						want = 2
					}
					if len(result.Content) != want {
						t.Fatal(call.Name, result.Content)
					}
					continue
				}
				want := "This conversation has gone " + test.count + " replies without a question. Send a new message if there is new work."
				if len(result.Content) != 2 {
					t.Fatal(call.Name, result.Content)
				}
				step, ok := result.Content[1].(*mcp.TextContent)
				if !ok || step.Text != want || step.Annotations == nil || len(step.Annotations.Audience) != 1 || step.Annotations.Audience[0] != "assistant" {
					t.Fatal(call.Name, result.Content[1])
				}
			}
		})
	}
}
