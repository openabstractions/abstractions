package agentconn

import (
	"context"
	"testing"

	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// In a turn another agent's message started, the approval tools are refused
// even when the person allowed that sender full tools, and the refusal
// asks the person nothing.
func TestReplyOnlyTurnRefusesApprovalToolsAndAsksNothing(t *testing.T) {
	b := &messagesBackend{contextName: "chat", replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomePermitted}, nil
		},
		native: func(context.Context) (nativeMessages, error) {
			t.Fatal("a refused approval call reached OpenAbstractions")
			return nil, nil
		},
	}
	b.replyOnly.Mark([]string{"peer-app"}, nil)
	for _, name := range gateway.ActionApprovalToolNames() {
		if reason := b.ReplyOnlyRefusal(t.Context(), name, nil); reason != replyOnlyApprovalRefusal {
			t.Fatalf("%s in a peer-started turn: %q", name, reason)
		}
	}
	if reason := b.ReplyOnlyRefusal(t.Context(), gateway.ToolMessagesSend, nil); reason != "" {
		t.Fatal("full tools from the sender did not apply", reason)
	}
}
