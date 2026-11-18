package agentconn

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A later sender with neither rule nor conversation Allow is a definite no,
// even when an earlier sender's rule lookup failed.
func TestReplyOnlyLaterSenderWithoutAllowIsAWithdrawal(t *testing.T) {
	probe := &messagesProbe{fullTools: map[string]int64{"app:a chat-a": math.MaxInt64}}
	b := &messagesBackend{
		application: "oa-claude-integration", instance: "owned", contextName: "chat-" + strings.Repeat("a", 48),
		native:    func(context.Context) (nativeMessages, error) { return probe, nil },
		replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(_ context.Context, subject string) (rightswire.Decision, error) {
			if subject == "app:a" {
				return rightswire.Decision{}, errors.New("rights unavailable")
			}
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
		},
	}
	b.replyOnly.Mark([]string{"a", "b"}, []wire.Message{{Header: wire.Header{MessageID: "m1", From: "app:a", FromContext: "chat-a", Kind: wire.KindNote}}})
	allowed, checked := b.checkFullTools(t.Context(), []string{"a", "b"})
	if allowed || !checked {
		t.Fatalf("sender b has no Allow at all, got allowed=%v checked=%v", allowed, checked)
	}
}
