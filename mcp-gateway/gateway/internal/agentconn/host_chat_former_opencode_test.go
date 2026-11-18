package agentconn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

// The key the OpenCode plugin of 0.9.0 started its helper with, and a
// headers watch id of its own.
const (
	openCode090Key   = "0123456789abcdef0123456789abcdef"
	openCode090Watch = "0123456789abcdef0123456789abcdee"
)

// openCode090Host is OpenCode's Host as adopters/opencode/integration
// serves it: its calls name no chat, it names chat-1 and the key at start,
// and its earlier start tool uses that Host's translation, copied here.
type openCode090Host struct{}

func (openCode090Host) ChatOf(context.Context, []byte) (wire.ChatBinding, error) {
	return wire.ChatBinding{}, errors.New("not found")
}

func (openCode090Host) ChatAtStart(context.Context) (wire.ChatBinding, error) {
	return wire.ChatBinding{ChatID: "chat-1", ChatTitle: "Chat 0"}, nil
}

func (openCode090Host) AdapterKeyAtStart() string { return openCode090Key }

func (openCode090Host) FormerChatStart() (FormerChatStart, bool) {
	return FormerChatStart{
		Schema:    map[string]any{"type": "object"},
		Arguments: openCodeFormerArguments,
		Answer: func(generic json.RawMessage) json.RawMessage {
			var fields map[string]string
			if json.Unmarshal(generic, &fields) != nil || fields == nil {
				return generic
			}
			fields["session_id"] = "chat-1"
			if _, ok := fields["context"]; !ok {
				fields["context"] = ""
			}
			out, _ := json.Marshal(fields)
			return out
		},
	}, true
}

func openCodeFormerArguments(raw json.RawMessage) (json.RawMessage, error) {
	var old struct {
		ChatTitle    *string `json:"chat_title"`
		LaunchFolder *string `json:"launch_folder"`
		HeadersWatch *struct {
			Watch      string `json:"watch"`
			AdapterKey string `json:"adapter_key"`
			Stop       bool   `json:"stop,omitempty"`
		} `json:"headers_watch"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&old); err != nil {
		return nil, err
	}
	if old.ChatTitle != nil && old.HeadersWatch != nil {
		return nil, errors.New("a rename and a headers watch in one start")
	}
	next := map[string]any{}
	if old.ChatTitle != nil {
		next["chat_title"] = *old.ChatTitle
	}
	if w := old.HeadersWatch; w != nil {
		next["adapter_key"] = w.AdapterKey
		watch := map[string]any{"watch": w.Watch}
		if w.Stop {
			watch["stop"] = true
		}
		next["headers_watch"] = watch
	}
	return json.Marshal(next)
}

// openCode090Start calls the earlier start until it answers other than
// unavailable, as the 0.9.0 plugin's bind loop does, and returns its fields.
func openCode090Start(t *testing.T, session *mcp.ClientSession, ctx context.Context, args map[string]any) map[string]any {
	t.Helper()
	for {
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "oa_opencode_session_start", Arguments: args})
		if err != nil {
			t.Fatal(err)
		}
		fields := map[string]any{}
		_ = json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &fields)
		if fields["outcome"] != "unavailable" || ctx.Err() != nil {
			return fields
		}
	}
}

// TestFormerChatStartFrom090Plugin: the calls of the 0.9.0 plugin, {},
// {launch_folder} and a headers watch with its nested key, answer observed
// in the chat named at start with session_id and adapter "accepted", as that
// release's decodeSessionStart requires; another key is refused.
func TestFormerChatStartFrom090Plugin(t *testing.T) {
	_, _, session, ctx, stop := serveStartHostAs(t, openCode090Host{}, "oa-opencode-integration")
	defer stop()
	for _, args := range []map[string]any{{}, {"launch_folder": `C:\project`}, {"headers_watch": map[string]any{"watch": openCode090Watch, "adapter_key": openCode090Key}}} {
		out := openCode090Start(t, session, ctx, args)
		if out["outcome"] != "observed" || out["session_id"] != "chat-1" || out["adapter"] != "accepted" || out["context"] == "" {
			t.Fatalf("%v answered %v", args, out)
		}
	}
	out := openCode090Start(t, session, ctx, map[string]any{"headers_watch": map[string]any{"watch": openCode090Watch, "adapter_key": "0123456789abcdef0123456789abcdea"}})
	if out["outcome"] != "refused" {
		t.Fatalf("another key: %v", out)
	}
}

// TestFormerChatStartFromPreview4Plugin: the preview 4 plugin's rename and
// its watch stop answer observed in the chat named at start; a rename with a
// watch stays invalid.
func TestFormerChatStartFromPreview4Plugin(t *testing.T) {
	_, _, session, ctx, stop := serveStartHostAs(t, openCode090Host{}, "oa-opencode-integration")
	defer stop()
	for _, args := range []map[string]any{{"chat_title": "Renamed"}, {"headers_watch": map[string]any{"watch": openCode090Watch, "adapter_key": openCode090Key, "stop": true}}} {
		if out := openCode090Start(t, session, ctx, args); out["outcome"] != "observed" || out["session_id"] != "chat-1" {
			t.Fatalf("%v answered %v", args, out)
		}
	}
	if out := openCode090Start(t, session, ctx, map[string]any{"chat_title": "x", "headers_watch": map[string]any{"watch": openCode090Watch, "adapter_key": openCode090Key}}); !strings.Contains(out["outcome"].(string), "invalid") {
		t.Fatalf("a rename with a watch: %v", out)
	}
}

func (openCode090Host) ChatLifecycle() bool { return true }
