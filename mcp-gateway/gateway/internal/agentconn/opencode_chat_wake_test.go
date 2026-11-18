package agentconn

import (
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// The OpenCode chat child reserves the same fixed, ticketed pointer as the
// Claude and Codex children. The runtime offers each new message one wake.
func TestOpenCodeChatReservesOneWakePointerPerNewMessage(t *testing.T) {
	shortenAgentTiming(t)
	_, ctx, _ := mainDiagnosticFixture(t)
	runtime := newChaosRuntime()
	session := openCodeChatSession(t, ctx, runtime, "ses_wake", "Wake chat", 1)
	type publicWatchResult struct {
		gateway.WatchMetadata
		Outcome string `json:"outcome"`
		Wake    string `json:"wake"`
	}
	call := func(name string, args map[string]any) publicWatchResult {
		t.Helper()
		out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || out.IsError || len(out.Content) != 1 {
			t.Fatal(out, err)
		}
		var value publicWatchResult
		if err := json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	watch := func(args map[string]any) publicWatchResult {
		t.Helper()
		args["wait_ms"] = 0
		return call("oa_messages_watch", args)
	}
	if idle := watch(map[string]any{}); idle.Outcome != "page" || idle.Wake != "" {
		t.Fatal("empty inbox offered a wake", idle)
	}
	runtime.deliver()
	first := watch(map[string]any{})
	if first.Wake == "" {
		t.Fatal("pending message produced no wake", first)
	}
	reserved := watch(map[string]any{"reserve_wake": first.Wake})
	if !validCodexWakeTicket(reserved.WakeTicket) || len(reserved.WakeTicket) != 8 || reserved.WakePointer == "" || !validWakePointer(reserved.WakePointer, reserved.WakeTicket, false) {
		t.Fatal("OpenCode chat reserved no fixed pointer", reserved)
	}
	if again := watch(map[string]any{"reserve_wake": first.Wake}); again.WakeTicket != "" {
		t.Fatal("the same wake reserved twice", again)
	}
	runtime.deliver()
	second := watch(map[string]any{})
	next := watch(map[string]any{"reserve_wake": second.Wake})
	if !validCodexWakeTicket(next.WakeTicket) || next.WakeTicket == reserved.WakeTicket || !validWakePointer(next.WakePointer, next.WakeTicket, true) {
		t.Fatal("a new message got no pointer of its own", next)
	}
	if again := watch(map[string]any{"reserve_wake": second.Wake}); again.WakeTicket != "" {
		t.Fatal("the same wake reserved twice", again)
	}
}
