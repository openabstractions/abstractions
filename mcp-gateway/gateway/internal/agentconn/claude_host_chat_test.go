package agentconn

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	facade "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// sessionHost is a Claude Host: every call is the chat its session names.
type sessionHost struct{ session string }

func (h sessionHost) ChatOf(context.Context, []byte) (wire.ChatBinding, error) {
	return wire.ChatBinding{ChatID: h.session}, nil
}

// TestClaudePlugServesTheModsSessionTools: the Claude plug lists every tool
// the Claude Mod calls through $.mcp.call, and answers the Mod's start and
// end calls with the fields and checks the Mod relies on.
func TestClaudePlugServesTheModsSessionTools(t *testing.T) {
	shortenAgentTiming(t)
	runtime := newChaosRuntime()
	const application, source = "oa-claude-integration", "source-1"
	const session = "0f8fad5b-d9cb-469f-a165-70867728950e"
	const key = "0123456789abcdef0123456789abcdef"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	presence, err := runtime.Announce(ctx, facade.ApplicationPresence{Application: application, LeaseMs: 60000, Contexts: []facade.ApplicationContext{{Name: source}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.InboxOpenChat(presence.Instance, source, "", wire.ChatBinding{}); err != nil {
		t.Fatal(err)
	}
	bound, err := bindMessagesBackend(new(chaosBackend), application, presence.Instance, source, func(context.Context) (nativeMessages, error) { return openCodeTitleView{runtime}, nil })
	if err != nil {
		t.Fatal(err)
	}
	b := bound.(*messagesBackend)
	configureInertChatPresence(b, runtime)
	st, ct := mcp.NewInMemoryTransports()
	done := make(chan error, 1)
	go func() {
		done <- hostChatServe(sessionHost{session}, addHostSessionTools)(ctx, gateway.NewServer(b), b, agentServe{transport: st})
	}()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "claude", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { client.Close(); cancel(); <-done }()

	listed := map[string]bool{}
	for tool, err := range client.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		listed[tool.Name] = true
	}
	for _, name := range modCalledTools(t) {
		// The Mod calls the background watch only after a start answers
		// background_watch "supported", which the plug never does.
		if !listed[name] && name != modBackgroundWatchTool {
			t.Errorf("the Claude Mod calls %s, which the plug does not list", name)
		}
	}

	// A model cannot reach the generic lifecycle tools: oa_tools_more adds
	// no chat group, and oa_chat_start and oa_chat_end are unknown.
	if _, err := client.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolToolsMore, Arguments: map[string]any{"group": "chat"}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{ToolChatStart, ToolChatEnd} {
		out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		if err == nil && !out.IsError {
			t.Fatalf("the Claude plug answered %s: %v", name, out.Content)
		}
	}
	listed = map[string]bool{}
	for tool, err := range client.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		listed[tool.Name] = true
	}
	if listed[ToolChatStart] || listed[ToolChatEnd] {
		t.Fatal("oa_tools_more listed a generic lifecycle tool on the Claude plug")
	}

	// A model's messages call before the Mod's start opens nothing.
	if out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolMessagesInboxOpen, Arguments: map[string]any{}}); err == nil && !out.IsError &&
		!strings.Contains(out.Content[0].(*mcp.TextContent).Text, `"unavailable"`) {
		t.Fatalf("a messages call before the start answered: %s", out.Content[0].(*mcp.TextContent).Text)
	}
	if _, err := client.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolMessagesRead, Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	b.chatMu.Lock()
	early, earlyID := b.chatReceiver, b.chatID
	b.chatMu.Unlock()
	if early != nil || earlyID != "" {
		t.Fatalf("a messages call before the start bound the session's chat %q", earlyID)
	}

	call := func(name string, args map[string]any) map[string]string {
		t.Helper()
		out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]string{}
		_ = json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &fields)
		return fields
	}
	// The Mod's first start carries the title, then a second the key.
	start := call(claudeSessionStartTool, map[string]any{"chat_title": "Plan the trip"})
	for start["outcome"] == "unavailable" && ctx.Err() == nil {
		start = call(claudeSessionStartTool, map[string]any{"chat_title": "Plan the trip"})
	}
	if start["outcome"] != "observed" || start["session_id"] != session || start["launch_facts"] != "supported" || start["adapter"] != "supported" || start["child_instance"] == "" || start["context"] == "" {
		t.Fatalf("first start: %v", start)
	}
	start = call(claudeSessionStartTool, map[string]any{"chat_title": "Plan the trip", "adapter_key": key})
	if start["outcome"] != "observed" || start["adapter"] != "accepted" {
		t.Fatalf("keyed start: %v", start)
	}
	if other := call(claudeSessionStartTool, map[string]any{"adapter_key": strings.Repeat("f", 32)}); other["adapter"] != "refused" {
		t.Fatalf("a second key registered: %v", other)
	}
	end := map[string]any{"child_instance": start["child_instance"], "session_id": session}
	if out := call(claudeSessionEndTool, end); out["outcome"] != "unavailable" {
		t.Fatalf("an end without the registered key ended the chat: %v", out)
	}
	end["adapter_key"] = key
	if out := call(claudeSessionEndTool, map[string]any{"child_instance": "other", "session_id": session, "adapter_key": key}); out["outcome"] != "unavailable" {
		t.Fatalf("an end with another child instance ended the chat: %v", out)
	}
	if out := call(claudeSessionEndTool, end); out["outcome"] != "ended" {
		t.Fatalf("end: %v", out)
	}
	start = call(claudeSessionStartTool, map[string]any{"adapter_key": key})
	for start["outcome"] == "unavailable" && ctx.Err() == nil {
		start = call(claudeSessionStartTool, map[string]any{"adapter_key": key})
	}
	if out := call(claudeSessionEndTool, map[string]any{"child_instance": start["child_instance"], "session_id": session, "adapter_key": key, "retire": true}); out["outcome"] != "retired" {
		t.Fatalf("retire: %v", out)
	}
	if out := call(claudeSessionStartTool, map[string]any{"adapter_key": key}); out["outcome"] != "unavailable" {
		t.Fatalf("a retired child started again: %v", out)
	}
	// A retired child serves a session that is no longer this conversation's:
	// a model's messages call does not open it again.
	if out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: gateway.ToolMessagesInboxOpen, Arguments: map[string]any{}}); err != nil ||
		!out.IsError && !strings.Contains(out.Content[0].(*mcp.TextContent).Text, `"unavailable"`) {
		t.Fatalf("a messages call reached a retired child's chat: %v, %v", out, err)
	}
	b.chatMu.Lock()
	receiver := b.chatReceiver
	b.chatMu.Unlock()
	if receiver != nil {
		t.Fatal("a retired child's chat receiver opened again")
	}
}

// modCalledTools is every tool name the Claude Mod passes to $.mcp.call.
func modCalledTools(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "connector", "claude-plugin", "hooks", "register.js"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	constants := map[string]string{}
	for _, m := range regexp.MustCompile(`const (\w+) = '(oa_\w+)'`).FindAllStringSubmatch(src, -1) {
		constants[m[1]] = m[2]
	}
	var names []string
	for _, m := range regexp.MustCompile(`\$\.mcp\.call\(server, *('(oa_\w+)'|(\w+))`).FindAllStringSubmatch(src, -1) {
		name := m[2]
		if name == "" {
			name = constants[m[3]]
		}
		if name == "" {
			t.Fatalf("the Mod calls a tool this test cannot name: %s", m[0])
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		t.Fatal("the Mod calls no tool")
	}
	return names
}
