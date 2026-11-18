package agentconn

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// A Codex chat holds a queued wake pointer while the person types. The
// adapter signals the person's turn, and that turn reads the message without a
// ticket: it keeps its tools. The adapter's turn end closes the person's turn,
// and the pointer's own ticketless read is limited again.
func TestAPersonsTurnKeepsToolsAfterReadingAMessage(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("7", 48)
	state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-codex-integration", instance: "owned", contextName: chat,
		native:    func(context.Context) (nativeMessages, error) { return probe, nil },
		replyOnly: new(gateway.ReplyOnlyTurn), adapter: new(messagesAdapter)}
	declareHostLikeCodex(b)
	b.useWakeState(state)
	ticket, err := state.Reserve(ctx, "0001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Pointer(ctx, ticket, ""); err != nil {
		t.Fatal(err)
	}
	if held, err := state.Held(ctx); err != nil || !held {
		t.Fatal("the pointer is not held", held, err)
	}
	key := strings.Repeat("cd", 16)
	if b.adapter.present(key) != "accepted" {
		t.Fatal("adapter key not registered")
	}
	client := replyOnlyServer(t, ctx, b)
	call := func(name string, args map[string]any) {
		t.Helper()
		if out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args}); err != nil || out.IsError {
			t.Fatal(name, out, err)
		}
	}
	note := wire.Message{Header: wire.Header{MessageID: "m1", From: "app:peer-app", FromContext: "source", To: "app:oa-codex-integration", Context: chat, Kind: wire.KindNote, ContextID: "thread", ExpiresUnixMs: messageExpiry(t)}, IdempotencyKey: "note-key", Body: "Hello."}

	call(gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0, "turn": "person", "prompt_id": "person-1", "adapter_key": key})
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{note}}
	call("oa_messages_wait", map[string]any{"wait_ms": 0})
	if b.replyOnly.Active() {
		t.Fatal("reading a message limited the person's turn")
	}
	if reason := b.ReplyOnlyRefusal(ctx, gateway.ToolApplicationsCall, nil); reason != "" {
		t.Fatal("the person's turn lost its tools:", reason)
	}

	call(gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0, "turn": "ended", "adapter_key": key})
	second := note
	second.Header.MessageID, second.IdempotencyKey = "m2", "note-key-2"
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{second}}
	call("oa_messages_wait", map[string]any{"wait_ms": 0})
	if !b.replyOnly.Active() {
		t.Fatal("the queued pointer's turn is not reply-only")
	}
}

// The person mark belongs to one prompt and ends at every pointer OA
// issues: a person signal without a prompt id frees no read, and a read
// after a pointer is the pointer's turn. A Codex chat start's key, which its
// model can send as well, latches nothing.
func TestAPersonMarkNeedsItsPromptAndEndsAtAPointer(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("8", 48)
	state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-codex-integration", instance: "owned", contextName: chat,
		native:    func(context.Context) (nativeMessages, error) { return probe, nil },
		replyOnly: new(gateway.ReplyOnlyTurn), adapter: new(messagesAdapter)}
	declareHostLikeCodex(b)
	b.useWakeState(state)
	model := strings.Repeat("ab", 16)
	// Codex's Host has no chat lifecycle tools (adopters/codex).
	if got := (&hostChatBinding{b: b, lifecycle: false}).presentAdapterFromCall(model); got != "refused" || b.adapter.latched() {
		t.Fatal("a Codex chat start latched a key from a call:", got)
	}
	ticket, err := state.Reserve(ctx, "0001")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Pointer(ctx, ticket, ""); err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("cd", 16)
	if b.adapter.present(key) != "accepted" {
		t.Fatal("adapter key not registered")
	}
	client := replyOnlyServer(t, ctx, b)
	call := func(name string, args map[string]any) {
		t.Helper()
		if out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args}); err != nil || out.IsError {
			t.Fatal(name, out, err)
		}
	}
	note := func(id string) []wire.Message {
		return []wire.Message{{Header: wire.Header{MessageID: id, From: "app:peer-app", FromContext: "source", To: "app:oa-codex-integration", Context: chat, Kind: wire.KindNote, ContextID: "thread", ExpiresUnixMs: messageExpiry(t)}, IdempotencyKey: id + "-key", Body: "Hello."}}
	}

	call(gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0, "turn": "person", "adapter_key": key})
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: note("m1")}
	call("oa_messages_wait", map[string]any{"wait_ms": 0})
	if !b.replyOnly.Active() {
		t.Fatal("a person signal without a prompt id freed the pointer's read")
	}

	call(gateway.ToolMessagesWatch, map[string]any{"wait_ms": 0, "turn": "person", "prompt_id": "person-2", "adapter_key": key})
	b.replyOnly.PointerIssued()
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: note("m2")}
	call("oa_messages_wait", map[string]any{"wait_ms": 0})
	if !b.replyOnly.Active() {
		t.Fatal("a read after a new pointer kept the person's tools")
	}
}

// Every OpenCode plugin a person may still run hands its helper the adapter
// key at start, in the helper's environment, and its chat start call
// carries no first key:
//
//	version                            key at start                      first key in a call
//	0.8.1 (published, 7984a9a776)      OA_OPENCODE_ADAPTER_KEY           none
//	0.9.0 (published, a5954a7064)      OA_OPENCODE_ADAPTER_KEY           none
//	preview .38 (75fae1bb91)           OA_OPENCODE_ADAPTER_KEY           none
//	Connection oc1 (205c6074f2)        OA_OPENCODE_ADAPTER_KEY           none
//	9062d02130                         OA_OPENCODE_ADAPTER_KEY           none
//
// Each descends from 4970383254, where messages.js starts the helper with
// that variable; its oa_opencode_session_start calls send adapter_key only
// inside headers_watch, with the key already latched. An OpenCode chat
// whose key was latched at start keeps matching it from a call, and a first
// key from a call latches nothing. The OpenCode Host hands its key at start.
func TestAnOpenCodeKeyLatchesAtStartOnly(t *testing.T) {
	key, model := strings.Repeat("cd", 16), strings.Repeat("ab", 16)
	fresh := &messagesBackend{application: "oa-opencode-integration", replyOnly: new(gateway.ReplyOnlyTurn)}
	if got := (&hostChatBinding{host: openCode090Host{}, b: fresh, lifecycle: true}).presentAdapterFromCall(model); got != "refused" {
		t.Fatal("a first key from a call latched:", got)
	}
	started := &messagesBackend{application: "oa-opencode-integration", replyOnly: new(gateway.ReplyOnlyTurn)}
	chat := &hostChatBinding{host: openCode090Host{}, b: started, lifecycle: true}
	if chat.presentAdapter(key) != "accepted" {
		t.Fatal("the key at start did not latch")
	}
	if chat.presentAdapterFromCall(key) != "accepted" || chat.presentAdapterFromCall(model) != "refused" {
		t.Fatal("a call does not match the key latched at start")
	}
}
