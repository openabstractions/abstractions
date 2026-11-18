package agentconn

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

const startKey = "123456789012345678901234567890aa"

// keyHost hands its plug startKey at start and reads calls as metaHost does.
type keyHost struct{ metaHost }

func (keyHost) AdapterKeyAtStart() string { return startKey }

// formerHost has an earlier start tool whose "name" argument is the chat
// title and whose answer carries "former".
type formerHost struct{ metaHost }

func (formerHost) FormerChatStart() (FormerChatStart, bool) {
	return FormerChatStart{
		Schema: map[string]any{"type": "object", "properties": map[string]any{"name": map[string]any{"type": "string"}}},
		Arguments: func(raw json.RawMessage) (json.RawMessage, error) {
			var old struct{ Name string }
			if err := json.Unmarshal(raw, &old); err != nil {
				return nil, err
			}
			return json.Marshal(map[string]string{"chat_title": old.Name})
		},
		Answer: func(raw json.RawMessage) json.RawMessage {
			var fields map[string]string
			_ = json.Unmarshal(raw, &fields)
			fields["former"] = "yes"
			out, _ := json.Marshal(fields)
			return out
		},
	}, true
}

func callStart(t *testing.T, session *mcp.ClientSession, name string, arguments map[string]any) (string, bool) {
	t.Helper()
	params := &mcp.CallToolParams{Name: name, Arguments: arguments}
	params.SetMeta(map[string]any{"example/chat": "chat-1"})
	for {
		out, err := session.CallTool(t.Context(), params)
		if err != nil {
			t.Fatal(err)
		}
		text := out.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, `"unavailable"`) || t.Context().Err() != nil {
			return text, out.IsError
		}
	}
}

// TestAdapterKeyAtStartLatchesBeforeFirstCall: the key a Host hands its plug
// at start is latched before any request; oa_chat_start answers adapter
// "accepted", another key is refused, and the start key is accepted.
func TestAdapterKeyAtStartLatchesBeforeFirstCall(t *testing.T) {
	_, _, session, _, stop := serveStartHost(t, keyHost{})
	defer stop()
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{}); failed || !strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("a start after a key at start: %s", text)
	}
	if text, _ := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": "123456789012345678901234567890bb"}); !strings.Contains(text, `"refused"`) {
		t.Fatalf("another key: %s", text)
	}
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": startKey}); failed {
		t.Fatalf("the start key: %s", text)
	}
}

// startKeyHost hands its plug key at start, which may be empty or malformed.
type startKeyHost struct {
	metaHost
	key string
}

func (h startKeyHost) AdapterKeyAtStart() string { return h.key }

// TestKeyAtStartHostLatchesNoKeyFromACall: a host that hands its plug the
// key at start latches no first key from a call when that key is missing or
// malformed, and the chat still binds without a key.
func TestKeyAtStartHostLatchesNoKeyFromACall(t *testing.T) {
	for name, key := range map[string]string{"missing": "", "malformed": "not-a-key"} {
		t.Run(name, func(t *testing.T) {
			_, _, session, _, stop := serveStartHostOn(t, startKeyHost{key: key}, "oa-opencode-integration", nil)
			defer stop()
			if text, _ := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": startKey}); !strings.Contains(text, `"refused"`) || strings.Contains(text, `"adapter":"accepted"`) {
				t.Fatalf("a first key from a call: %s", text)
			}
			if text, failed := callStart(t, session, ToolChatStart, map[string]any{}); failed || strings.Contains(text, `"adapter":"accepted"`) {
				t.Fatalf("a plain start after the refused key: %s", text)
			}
		})
	}
}

// wrapperHost has the plug wrapper's shape for a Host whose program hands
// no key at start, such as Claude: AdapterKeyAtStart answers "" and
// HandsAdapterKeyAtStart false.
type wrapperHost struct{ metaHost }

func (wrapperHost) AdapterKeyAtStart() string    { return "" }
func (wrapperHost) HandsAdapterKeyAtStart() bool { return false }

// TestKeyFromACallLatchesForAHostWithoutAKeyAtStart: a host whose program
// hands no key at start, behind the plug wrapper, latches its host piece's
// first key from the keyed start, and a later start with another key is
// refused.
func TestKeyFromACallLatchesForAHostWithoutAKeyAtStart(t *testing.T) {
	_, _, session, _, stop := serveStartHostOn(t, wrapperHost{}, "fixture-plug", nil)
	defer stop()
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": startKey}); failed || !strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("the host piece's keyed start: %s", text)
	}
	if text, _ := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": "123456789012345678901234567890bb"}); !strings.Contains(text, `"reason":"adapter_key"`) {
		t.Fatalf("a start with another key: %s", text)
	}
}

// TestChatEndNeedsTheLatchedKey: oa_chat_end of a chat with a latched key is
// refused without that key or with another, as a turn signal is, and ends the
// chat with it.
func TestChatEndNeedsTheLatchedKey(t *testing.T) {
	_, _, session, _, stop := serveStartHost(t, keyHost{})
	defer stop()
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{}); failed {
		t.Fatalf("start: %s", text)
	}
	for _, arguments := range []map[string]any{{}, {"adapter_key": "123456789012345678901234567890bb"}} {
		if text, failed := callStart(t, session, ToolChatEnd, arguments); !failed || !strings.Contains(text, `"refused"`) {
			t.Fatalf("an end with %v: %s", arguments, text)
		}
	}
	if text, failed := callStart(t, session, ToolChatEnd, map[string]any{"adapter_key": startKey}); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("an end with the latched key: %s", text)
	}
}

// TestFormerChatStartServesOnlyTableNames: a Host with an earlier start
// tool gets it under the former-names form of its plug's declaration name,
// translated both ways: a catalogue helper base gives its entry's name, any
// other app its own. A Host without one gets none. A name outside the
// registry's grammar, or a tool among oa_chat_* and oa_messages_*, is left
// out with one log line naming it.
func TestFormerChatStartServesOnlyTableNames(t *testing.T) {
	var logged bytes.Buffer
	var logMu sync.Mutex
	log.SetOutput(&syncWriter{w: &logged, mu: &logMu})
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	formerTools := func(host HostChat, application string, prepare ...func(*mcp.Server)) []string {
		t.Helper()
		var add func(*mcp.Server)
		if len(prepare) > 0 {
			add = prepare[0]
		}
		// One server runs at a time: each start shortens the shared timing.
		_, _, session, _, stop := serveStartHostOn(t, host, application, add)
		defer stop()
		tools, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		var extra []string
		for _, tool := range tools.Tools {
			if strings.HasSuffix(tool.Name, "_session_start") {
				extra = append(extra, tool.Name)
			}
		}
		return extra
	}
	for application, want := range map[string]string{
		"oa-opencode-integration": "oa_opencode_session_start",
		"fixture-plug":            "oa_fixture-plug_session_start",
	} {
		if extra := formerTools(formerHost{}, application); len(extra) != 1 || extra[0] != want {
			t.Fatalf("%s's former start tools: %q, want %s", application, extra, want)
		}
	}
	const former = "oa_opencode_session_start"
	_, _, session, _, stop := serveStartHostAs(t, formerHost{}, "oa-opencode-integration")
	if text, failed := callStart(t, session, former, map[string]any{"name": "Plan"}); failed || !strings.Contains(text, `"observed"`) || !strings.Contains(text, `"former":"yes"`) {
		t.Fatalf("the former start: %s", text)
	}
	if text, failed := callStart(t, session, former, map[string]any{"name": 7}); !failed || !strings.Contains(text, `"invalid"`) {
		t.Fatalf("untranslatable arguments: %s", text)
	}
	stop()
	if extra := formerTools(metaHost{}, "fixture-plug"); len(extra) != 0 {
		t.Fatalf("a Host without an earlier start got %q", extra)
	}
	// A tool the server already lists keeps its own handler.
	const taken = "oa_fixture-taken_session_start"
	listed := func(server *mcp.Server) {
		server.AddTool(&mcp.Tool{Name: taken, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "fixture"}}}, nil
		})
	}
	_, _, session, _, stop = serveStartHostOn(t, formerHost{}, "fixture-taken", listed)
	text, _ := callStart(t, session, taken, map[string]any{"name": "Plan"})
	stop()
	logMu.Lock()
	collided := logged.String()
	logMu.Unlock()
	if text != "fixture" || !strings.Contains(collided, "the former start name "+taken+" is a tool the plug already lists") {
		t.Fatalf("the listed tool answered %q; log:\n%s", text, collided)
	}
	for application, line := range map[string]string{
		"Fixture Plug": `the declaration name "Fixture Plug" is outside the registry's name grammar`,
		"messages":     "the former start name oa_messages_session_start lies among oa_chat_* and oa_messages_*",
	} {
		if extra := formerTools(formerHost{}, application); len(extra) != 0 {
			t.Fatalf("%q got %q", application, extra)
		}
		logMu.Lock()
		text := logged.String()
		logMu.Unlock()
		if !strings.Contains(text, line) {
			t.Fatalf("no log line %q in:\n%s", line, text)
		}
	}
}

// TestHiddenToolGroupsHoldNoFormerStartName: every tool a plug's session can
// disclose through oa_tools_more lies outside the oa_<name>_session_start
// form, so the former start check may read only the visible list.
func TestHiddenToolGroupsHoldNoFormerStartName(t *testing.T) {
	_, _, session, _, stop := serveStartHostAs(t, metaHost{}, "fixture-plug")
	defer stop()
	all, err := gateway.DiscloseAll(t.Context(), session)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) == 0 {
		t.Fatal("the disclosed list is empty")
	}
	for _, tool := range all {
		if strings.HasPrefix(tool.Name, "oa_") && strings.HasSuffix(tool.Name, "_session_start") {
			t.Fatalf("the disclosed tool %s has the former start form", tool.Name)
		}
	}
}
