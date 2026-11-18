package gateway

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// replyOnlyRecorder refuses oa_inference_job_submit as a reply-only turn
// would, and records every name the gate saw.
type replyOnlyRecorder struct {
	*fixtureBackend
	seen []string
}

func (b *replyOnlyRecorder) ReplyOnlyRefusal(_ context.Context, name string, _ json.RawMessage) string {
	b.seen = append(b.seen, name)
	if name == ToolJobSubmit {
		return "fixture: reply-only turn"
	}
	return ""
}

func toolText(t *testing.T, out *mcp.CallToolResult, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Content) != 1 {
		t.Fatalf("content: %#v", out.Content)
	}
	return out.Content[0].(*mcp.TextContent).Text
}

func TestToolsCallIsTheInnerToolsCall(t *testing.T) {
	b := &replyOnlyRecorder{fixtureBackend: &fixtureBackend{}}
	server := NewServer(b)
	for _, name := range []string{"oa_chat_start", "oa_chat_end"} {
		mcp.AddTool(server, &mcp.Tool{Name: name}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{}, nil, nil
		})
	}
	DirectOnly(server, "oa_chat_start", "oa_chat_end")
	GuardServer(server, nil)
	_, cs := connectedToServer(t, server, "fixture", "2026-07-28")
	ctx := t.Context()

	list, err := cs.ListTools(ctx, nil)
	if err != nil || !toolListed(list, ToolToolsCall) || toolListed(list, ToolJobSubmit) || toolListed(list, ToolJobStatus) {
		t.Fatalf("listed: %v %v", list, err)
	}

	submit := map[string]any{"request_key": "k", "profile": "video", "model": "m", "prompt": "p"}
	direct, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolJobSubmit, Arguments: submit})
	directText := toolText(t, direct, err)
	wrapped, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": ToolJobSubmit, "arguments": submit}})
	if text := toolText(t, wrapped, err); text != directText || !wrapped.IsError || directText != "fixture: reply-only turn" {
		t.Fatalf("refusal differs: direct %q, through oa_tools_call %q", directText, text)
	}
	for _, name := range b.seen {
		if name == ToolToolsCall {
			t.Fatalf("a check saw the outer name: %v", b.seen)
		}
	}

	status := map[string]any{"handle": strings.Repeat("A", 32)}
	direct, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolJobStatus, Arguments: status})
	directText = toolText(t, direct, err)
	wrapped, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": ToolJobStatus, "arguments": status}})
	if text := toolText(t, wrapped, err); text != directText || wrapped.IsError != direct.IsError {
		t.Fatalf("hidden tool answers differ: direct %q, through oa_tools_call %q", directText, text)
	}

	for _, name := range []string{ToolModels, ToolVideoGenerate, "oa_chat_start", "oa_chat_end"} {
		listed, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": name, "arguments": map[string]any{}}})
		if text := toolText(t, listed, err); !listed.IsError || !strings.Contains(text, "Call "+name+" directly") {
			t.Fatalf("listed tool %s through oa_tools_call: %q", name, text)
		}
	}
	for _, name := range b.seen {
		if name == ToolModels || name == ToolMessagesSend {
			t.Fatalf("a listed tool reached the checks through oa_tools_call: %v", b.seen)
		}
	}

	self, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": ToolToolsCall}})
	if text := toolText(t, self, err); !self.IsError || !strings.Contains(text, "cannot call itself") {
		t.Fatalf("self call: %q", text)
	}
	// This server's backend serves no messages or pictures, so those
	// core names are unknown here too.
	for _, name := range []string{"oa_models", "nothing", ToolMessagesSend, ToolImageGenerate} {
		absent, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": name}})
		if text := toolText(t, absent, err); !absent.IsError || !strings.Contains(text, "There is no OpenAbstractions tool "+name) {
			t.Fatalf("unregistered tool %s through oa_tools_call: %q", name, text)
		}
	}
	unknown, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": "oa_nothing_here"}})
	if text := toolText(t, unknown, err); !unknown.IsError || !strings.Contains(text, "inference") {
		t.Fatalf("unknown tool: %q", text)
	}
}

func TestToolsCallRefusesOnlyWhatThisSessionsListShowed(t *testing.T) {
	b := &replyOnlyRecorder{fixtureBackend: &fixtureBackend{}}
	_, cs := connected(t, b, "fixture", "2026-07-28")
	ctx := t.Context()
	// Before any tools/list nothing is shown, so a core tool is reachable.
	before, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": ToolModels}})
	if text := toolText(t, before, err); strings.Contains(text, "directly") {
		t.Fatalf("a tool no list showed was refused: %q", text)
	}
	list, err := cs.ListTools(ctx, nil)
	if err != nil || !toolListed(list, ToolModels) || toolListed(list, ToolJobSubmit) {
		t.Fatalf("listed: %v %v", list, err)
	}
	listed, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": ToolModels}})
	if text := toolText(t, listed, err); !listed.IsError || !strings.Contains(text, "Call "+ToolModels+" directly") {
		t.Fatalf("listed tool through oa_tools_call: %q", text)
	}
	b.seen = nil
	submit := map[string]any{"request_key": "k", "profile": "video", "model": "m", "prompt": "p"}
	hidden, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: ToolToolsCall, Arguments: map[string]any{"tool": ToolJobSubmit, "arguments": submit}})
	if text := toolText(t, hidden, err); strings.Contains(text, "directly") || len(b.seen) == 0 || b.seen[len(b.seen)-1] != ToolJobSubmit {
		t.Fatalf("an unlisted tool did not reach the inner checks: %q %v", text, b.seen)
	}
}
