package main

import (
	"context"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// claudeHoldProbe is how often the test looks for the held start; it bounds
// nothing, the test context does.
const claudeHoldProbe = time.Millisecond

// 2026-12-05: while OA refused the connector the Mod retried its start every
// 30 s, 120 rows an hour in Claude's ledger. An unbound start now waits for
// the next admission, so an outage costs the Mod one call.
func TestClaudeSessionStartHoldsThroughAnOutageUntilAdmission(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "opaque-vendor-session")
	_, diagnosticContext, _ := diagnosticFixture(t)
	ctx, cancel := context.WithTimeout(diagnosticContext, claudeTestTransportBudget)
	defer cancel()
	admission := new(agentToolAdmission)
	admission.supervise()
	b := &messagesBackend{application: "oa-claude-integration", status: &messagesInboxStatus{admission: admission}}
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() { done <- runClaudeChatServer(ctx, gateway.NewServer(b), b, st) }()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { client.Close(); cancel(); <-done }()
	answered := make(chan *mcp.CallToolResult, 1)
	go func() {
		out, _ := client.CallTool(ctx, &mcp.CallToolParams{Name: claudeSessionStartTool, Arguments: map[string]any{}})
		answered <- out
	}()
	// The held start waits on the gate's next confirmation.
	for {
		admission.mu.Lock()
		held := admission.confirmed != nil
		admission.mu.Unlock()
		if held {
			break
		}
		select {
		case out := <-answered:
			t.Fatal("the start answered during the outage instead of waiting", out)
		case <-ctx.Done():
			t.Fatal("the start never waited for admission")
		case <-time.After(claudeHoldProbe):
		}
	}
	select {
	case out := <-answered:
		t.Fatal("the start answered during the outage instead of waiting", out)
	default:
	}
	admission.confirm(time.Now().Add(agentPresenceLease))
	select {
	case out := <-answered:
		if out == nil {
			t.Fatal("the held start failed after admission")
		}
	case <-ctx.Done():
		t.Fatal("the held start did not answer after admission")
	}
}
