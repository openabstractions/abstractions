package agentconn

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// formerEndHost has earlier start and end tools that pass their arguments
// through and mark each answer "former".
type formerEndHost struct{ metaHost }

func passThrough() (map[string]any, func(json.RawMessage) (json.RawMessage, error), func(json.RawMessage) json.RawMessage) {
	key := map[string]any{"type": "string"}
	return map[string]any{"type": "object", "properties": map[string]any{"adapter_key": key}},
		func(raw json.RawMessage) (json.RawMessage, error) { return raw, nil },
		func(raw json.RawMessage) json.RawMessage {
			var fields map[string]any
			_ = json.Unmarshal(raw, &fields)
			fields["former"] = "yes"
			out, _ := json.Marshal(fields)
			return out
		}
}

func (formerEndHost) FormerChatStart() (FormerChatStart, bool) {
	schema, arguments, answer := passThrough()
	return FormerChatStart{Schema: schema, Arguments: arguments, Answer: answer}, true
}

func (formerEndHost) FormerChatEnd() (FormerChatEnd, bool) {
	schema, arguments, answer := passThrough()
	return FormerChatEnd{Schema: schema, Arguments: arguments, Answer: answer}, true
}

// TestFormerChatEndThroughGenericEnd: the latched key decides a chat's
// lifecycle under either name; before a key latches, the form of the first
// start decides; the lifecycle tools and oa_messages_watch are listed from
// the start, and either end clears the relay's record of either start.
func TestFormerChatEndThroughGenericEnd(t *testing.T) {
	provenTurnHost(t, "fixture-plug")
	_, _, session, _, stop := serveStartHostOn(t, formerEndHost{}, "fixture-plug", nil)
	defer stop()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, tool := range tools.Tools {
		listed[tool.Name] = true
	}
	const start, end = "oa_fixture-plug_session_start", "oa_fixture-plug_session_end"
	for _, name := range []string{start, end, ToolChatStart, ToolChatEnd, "oa_messages_watch"} {
		if !listed[name] {
			t.Fatalf("%s is not listed: %v", name, listed)
		}
	}
	key := map[string]any{"adapter_key": startKey}
	other := map[string]any{"adapter_key": "ffffffffffffffffffffffffffffffff"}
	if text, failed := callStart(t, session, start, key); failed || !strings.Contains(text, `"observed"`) || !strings.Contains(text, `"former"`) {
		t.Fatalf("former start: %s", text)
	}
	for _, name := range []string{ToolChatStart, start} {
		if text, failed := callStart(t, session, name, other); !failed || !strings.Contains(text, `"adapter_key"`) {
			t.Fatalf("%s with another key: %s", name, text)
		}
	}
	for _, name := range []string{ToolChatEnd, end} {
		if text, failed := callStart(t, session, name, map[string]any{}); !failed || !strings.Contains(text, `"adapter_key"`) {
			t.Fatalf("%s without the key: %s", name, text)
		}
	}
	if text, failed := callStart(t, session, ToolChatStart, key); failed || !strings.Contains(text, `"observed"`) {
		t.Fatalf("the holder's oa_chat_start after a former start: %s", text)
	}
	if text, failed := callStart(t, session, ToolChatEnd, key); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("the holder's oa_chat_end: %s", text)
	}
	if text, failed := callStart(t, session, start, key); failed || !strings.Contains(text, `"observed"`) {
		t.Fatalf("the holder's former start after the end: %s", text)
	}
	if text, failed := callStart(t, session, end, key); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("the holder's former end: %s", text)
	}
	binding := plugBindingTools("fixture-plug", true)
	if binding[start] != end || binding[ToolChatStart] != ToolChatEnd {
		t.Fatalf("binding calls %v", binding)
	}
	// The relay clears its record on any end among the binding calls' ends.
	ends := map[string]bool{}
	for _, e := range binding {
		ends[e] = true
	}
	if !ends[ToolChatEnd] || !ends[end] {
		t.Fatalf("the relay does not end both starts on both ends: %v", binding)
	}

	// Unlatched, with no form: a plain start sets none, an end of either
	// form ends the binding and latches nothing, and the first accepted
	// keyed start latches whatever form preceded it.
	_, _, plain, _, stopPlain := serveStartHostOn(t, formerEndHost{}, "fixture-plug", nil)
	defer stopPlain()
	if text, failed := callStart(t, plain, start, map[string]any{}); failed || !strings.Contains(text, `"observed"`) {
		t.Fatalf("plain former start: %s", text)
	}
	if text, failed := callStart(t, plain, ToolChatEnd, map[string]any{}); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("oa_chat_end with no form: %s", text)
	}
	if text, failed := callStart(t, plain, start, map[string]any{}); failed || !strings.Contains(text, `"observed"`) || strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("plain former start after the end: %s", text)
	}
	if text, failed := callStart(t, plain, end, map[string]any{}); failed || !strings.Contains(text, `"ended"`) {
		t.Fatalf("the former end with no form: %s", text)
	}
	if text, failed := callStart(t, plain, start, map[string]any{}); failed || !strings.Contains(text, `"observed"`) {
		t.Fatalf("plain former start again: %s", text)
	}
	if text, failed := callStart(t, plain, ToolChatStart, key); failed || !strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("the keyed oa_chat_start after a plain former start: %s", text)
	}
	if text, failed := callStart(t, plain, start, other); !failed || !strings.Contains(text, `"adapter_key"`) {
		t.Fatalf("a former start with another key after the latch: %s", text)
	}
	if text, failed := callStart(t, plain, ToolChatStart, map[string]any{"chat_title": "Renamed", "adapter_key": startKey}); failed || !strings.Contains(text, `"observed"`) {
		t.Fatalf("the holder's rename: %s", text)
	}
}

// noLifecycleHost is a Host whose program's host pieces call no lifecycle
// tool.
type noLifecycleHost struct{ HostChat }

// TestNoLifecycleToolsWithoutHostPieces: a Host without HostChatLifecycle
// lists neither lifecycle tool, a call answers unknown tool, and no key
// latches for oa_messages_watch.
func TestNoLifecycleToolsWithoutHostPieces(t *testing.T) {
	_, _, session, _, stop := serveStartHostOn(t, noLifecycleHost{metaHost{}}, "fixture-plug", nil)
	defer stop()
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, tool := range tools.Tools {
		listed[tool.Name] = true
	}
	if listed[ToolChatStart] || listed[ToolChatEnd] || !listed["oa_messages_watch"] {
		t.Fatalf("listed %v", listed)
	}
	for _, name := range []string{ToolChatStart, ToolChatEnd} {
		out, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"adapter_key": startKey}})
		if err == nil && out.IsError {
			err = errors.New(out.Content[0].(*mcp.TextContent).Text)
		}
		if err == nil || !strings.Contains(err.Error(), "unknown tool") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if text, _ := callStart(t, session, "oa_messages_watch", map[string]any{"revision": "", "wait_ms": 0, "adapter_key": startKey, "turn": "person"}); !strings.Contains(text, `"adapter_key"`) {
		t.Fatalf("a keyed turn signal: %s", text)
	}
}

// TestModelCallBeforeStartKeepsTheKeyFree: in a new chat whose model reads
// before the host piece starts the chat, the read binds the chat and the
// host piece's later keyed oa_chat_start is accepted.
func TestModelCallBeforeStartKeepsTheKeyFree(t *testing.T) {
	provenTurnHost(t, "fixture-plug")
	_, _, session, _, stop := serveStartHostOn(t, metaHost{}, "fixture-plug", nil)
	defer stop()
	if text, failed := callStart(t, session, "oa_messages_inbox_open", map[string]any{}); failed {
		t.Fatalf("the model's first read: %s", text)
	}
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": startKey}); failed || !strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("the host piece's keyed start after the read: %s", text)
	}
}

// TestKeyAfterPlainStartReachesTheReceiver: a host piece that starts its
// chat without a key and presents one on a later start has that key
// admitted by the chat receiver's watch.
func TestKeyAfterPlainStartReachesTheReceiver(t *testing.T) {
	provenTurnHost(t, "fixture-plug")
	_, _, session, _, stop := serveStartHostOn(t, metaHost{}, "fixture-plug", nil)
	defer stop()
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{}); failed {
		t.Fatalf("the plain start: %s", text)
	}
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": startKey}); failed || !strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("the keyed start: %s", text)
	}
	if text, _ := callStart(t, session, "oa_messages_watch", map[string]any{"revision": "", "wait_ms": 0, "adapter_key": startKey}); strings.Contains(text, `"adapter_key"`) {
		t.Fatalf("the receiver refused the latched key: %s", text)
	}
}

// A host that does not state how each turn starts still starts its chat with
// a key from a call, and its chat lists no action approval tool.
func TestKeyedStartWithoutTurnStatesAnswersNoApproval(t *testing.T) {
	_, _, session, _, stop := serveStartHostOn(t, metaHost{}, "fixture-plug", nil)
	defer stop()
	if text, failed := callStart(t, session, ToolChatStart, map[string]any{"adapter_key": startKey}); failed || !strings.Contains(text, `"adapter":"accepted"`) {
		t.Fatalf("the keyed start: %s", text)
	}
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "oa_asks_list_action_approvals" {
			t.Fatal("a host that states no turn start lists the approval tools")
		}
	}
}
