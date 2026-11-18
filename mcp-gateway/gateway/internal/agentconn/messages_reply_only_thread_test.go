package agentconn

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// Owner 2026-11-28 on installed 0.8.1: Codex's two notes woke a Claude chat.
// oa_messages_reply on the note answered forbidden, and oa_messages_send to
// Codex in the same thread was refused as reply-only. S5 allows replying in
// that thread and refuses only sends to anyone other than the thread's
// sender and new threads. These tests run the production MCP server and its
// reply-only middleware over the gateway backend.

// replyOnlyThreadNotes are the woken turn's two peer notes from one chat.
func replyOnlyThreadNotes(to, chat string) []wire.Message {
	note := func(id, body string) wire.Message {
		return wire.Message{Header: wire.Header{MessageID: id, From: "app:peer-app", FromContext: "peer-chat", To: to, Context: chat, Kind: wire.KindNote, Subject: "status",
			ContextID: "thread-1", ExpiresUnixMs: time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()}, IdempotencyKey: "key-" + id, Body: body}
	}
	return []wire.Message{note("n1", "Build is green."), note("n2", "Please check the log.")}
}

// replyOnlyThreadChecks drives one woken turn that read replyOnlyThreadNotes.
func replyOnlyThreadChecks(t *testing.T, call func(string, map[string]any) *mcp.CallToolResult, probe *messagesProbe, refusal string) {
	t.Helper()
	expires := time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()

	// A reply to a note the turn read reaches OA and is threaded there.
	if out := call(gateway.ToolMessagesReply, map[string]any{"message_id": "n2", "body": "Checked, all fine."}); out.IsError || probe.replyID != "n2" {
		t.Fatal("reply to a peer's note", toolText(out), probe.replyID)
	}
	// A send to the note's sender chat, prepared form, in the thread.
	sends := 0
	sent := func(args map[string]any) bool {
		t.Helper()
		before := probe.request
		probe.request = wire.SendRequest{}
		out := call(gateway.ToolMessagesSend, args)
		ok := !out.IsError && probe.request.To != ""
		if !ok {
			probe.request = before
		} else {
			sends++
		}
		return ok
	}
	if !sent(map[string]any{"to": "app:peer-app", "context": "peer-chat", "kind": "note", "subject": "Re: status", "body": "Thanks.", "idempotency_key": "k1", "expires_unix_ms": expires}) ||
		probe.request.To != "app:peer-app" || probe.request.Context != "peer-chat" {
		t.Fatal("prepared send to the thread's sender", probe.request)
	}
	// A note threaded to the note it answers.
	if !sent(map[string]any{"to": "app:peer-app", "context": "peer-chat", "kind": "note", "body": "Threaded.", "idempotency_key": "k2", "expires_unix_ms": expires, "reply_to": "n1"}) || probe.request.ReplyTo != "n1" {
		t.Fatal("threaded note to the thread's sender", probe.request)
	}
	// The one-call form without a context prepares for the thread's chat.
	probe.prepareResult = wire.PrepareResult{Outcome: wire.OutcomePage, SendRequest: &wire.SendRequest{To: "app:peer-app", Context: "peer-chat", Kind: wire.KindNote, Body: "Thanks again.", IdempotencyKey: "p1", ExpiresUnixMs: expires}}
	if !sent(map[string]any{"receiver": "app:peer-app", "kind": "note", "body": "Thanks again."}) || probe.prepareRequest.Context != "peer-chat" || probe.request.Context != "peer-chat" {
		t.Fatal("one-call send to the thread's sender", probe.prepareRequest, probe.request)
	}
	// Prepare is read-only and passes.
	if out := call(gateway.ToolMessagesPrepare, map[string]any{"receiver": "app:peer-app", "body": "x"}); out.IsError && strings.Contains(toolText(out), "This turn was started") {
		t.Fatal("prepare was refused", toolText(out))
	}

	// Anyone else, a new thread, a withdrawal and an unread reply_to stay refused.
	for _, args := range []map[string]any{
		{"to": "app:other-app", "context": "peer-chat", "kind": "note", "body": "x", "idempotency_key": "r1", "expires_unix_ms": expires},
		{"to": "app:peer-app", "context": "new-chat", "kind": "note", "body": "x", "idempotency_key": "r2", "expires_unix_ms": expires},
		{"receiver": "app:other-app", "body": "x"},
		{"receiver": "app:peer-app", "context": "new-chat", "body": "x"},
		{"to": "app:peer-app", "context": "peer-chat", "kind": "note", "body": "x", "idempotency_key": "r3", "expires_unix_ms": expires, "withdraw": "n1"},
		{"to": "app:peer-app", "context": "peer-chat", "kind": "note", "body": "x", "idempotency_key": "r4", "expires_unix_ms": expires, "reply_to": "unread"},
	} {
		want := refusal
		if args["reply_to"] == "unread" {
			want = replyOnlyEarlierMessage
		}
		if out := call(gateway.ToolMessagesSend, args); !out.IsError || toolText(out) != want {
			t.Fatal("a send outside the thread was not refused", args, toolText(out))
		}
	}
	// Prepare choosing another chat of the sender's program is refused at the
	// backend, before anything is sent.
	probe.prepareResult.SendRequest.Context = "other-chat"
	probe.request = wire.SendRequest{}
	if out := call(gateway.ToolMessagesSend, map[string]any{"receiver": "app:peer-app", "context": "peer-chat", "body": "x"}); probe.request.To != "" || !strings.Contains(toolText(out), "reply_only_thread") {
		t.Fatal("a send Prepare routed to another chat went out", probe.request, toolText(out))
	}
	if sends != 3 {
		t.Fatal(sends)
	}
}

// Codex: OA's tools are the only enforcement; the turn its ticket started
// replies to a note and sends to the note's sender in that thread.
// The live clock is part of the fixture. Keep notes and answers valid for
// the entire test instead of turning replay tests into expiry tests.
const replyOnlyFixtureLifetime = time.Hour

func TestReplyOnlyCodexTurnRepliesToANoteAndSendsInItsThread(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("8", 48)
	state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-codex-integration", instance: "owned", contextName: chat,
		native: func(context.Context) (nativeMessages, error) { return probe, nil }, replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
		}}
	declareHostLikeCodex(b)
	b.useWakeState(state)
	client := replyOnlyServer(t, ctx, b)
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	ticket, err := state.Reserve(ctx, "0001")
	if err != nil || ticket == "" {
		t.Fatal(ticket, err)
	}
	if _, err := state.Pointer(ctx, ticket, ""); err != nil {
		t.Fatal(err)
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: replyOnlyThreadNotes("app:oa-codex-integration", chat)}
	if out := call(gateway.ToolMessagesWait, map[string]any{"wake_ticket": ticket, "wait_ms": 0}); out.IsError {
		t.Fatal(toolText(out))
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage}
	if out := call(gateway.ToolApplicationsCall, map[string]any{"application": "comfy", "instance": "i1", "tool": "queue_prompt", "arguments": map[string]any{}}); !out.IsError || toolText(out) != codexReplyOnlyRefusal {
		t.Fatal("the woken turn was not reply-only", toolText(out))
	}
	replyOnlyThreadChecks(t, call, probe, codexReplyOnlyRefusal)
}

// Claude and OpenCode: the adapter's keyed reservation marks the turn, which
// then reads the notes; OA's tools follow the same thread rule. The hosts'
// hooks pass these OA tools to OA (register.test.mjs, reply-only.test.mjs).
func TestReplyOnlyAdapterTurnRepliesToANoteAndSendsInItsThread(t *testing.T) {
	for _, application := range []string{"oa-claude-integration", "oa-opencode-integration"} {
		t.Run(application, func(t *testing.T) {
			_, ctx, _ := mainDiagnosticFixture(t)
			binding := receiverTestBinding(t)
			chat := "chat-" + strings.Repeat("9", 48)
			state, err := hostWakeReceipt(ctx, application, chat, binding.thread)
			if err != nil {
				t.Fatal(err)
			}
			notes := replyOnlyThreadNotes("app:"+application, chat)
			probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Wake: "0001", Headers: []wire.Header{notes[0].Header, notes[1].Header}}}
			b := &messagesBackend{Backend: &replyOnlyOA{}, application: application, instance: "owned", contextName: chat,
				native: func(context.Context) (nativeMessages, error) { return probe, nil }, adapter: new(messagesAdapter), replyOnly: new(gateway.ReplyOnlyTurn),
				decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
					return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
				}}
			b.useWakeState(state)
			key := strings.Repeat("ab", 16)
			b.adapter.present(key)
			if watched, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: "0001"}); err != nil || watched.WakeTicket == "" {
				t.Fatal("the reservation did not mark the turn", watched, err)
			}
			client := replyOnlyServer(t, ctx, b)
			call := func(name string, args map[string]any) *mcp.CallToolResult {
				t.Helper()
				out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
				if err != nil {
					t.Fatal(name, err)
				}
				return out
			}
			// Before the turn reads a note, no thread is open to it.
			if out := call(gateway.ToolMessagesSend, map[string]any{"to": "app:peer-app", "context": "peer-chat", "kind": "note", "body": "x", "idempotency_key": "early", "expires_unix_ms": time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()}); !out.IsError {
				t.Fatal("a send before any read passed")
			}
			probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: notes}
			if out := call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0}); out.IsError {
				t.Fatal(toolText(out))
			}
			probe.page = wire.Page{Outcome: wire.OutcomePage}
			replyOnlyThreadChecks(t, call, probe, replyOnlyRefusal)
			// The person's turn ends the mark: every send passes again.
			if _, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, Turn: "person"}); err != nil {
				t.Fatal(err)
			}
			if reason := b.ReplyOnlyRefusal(ctx, gateway.ToolMessagesSend, []byte(`{"receiver":"app:other-app","body":"x"}`)); reason != "" {
				t.Fatal("the person's turn stayed reply-only", reason)
			}
		})
	}
}

// J-MSG-WAKE (release/sandbox_journeys.py): OpenCode's note wakes Claude's
// chat; the reply-only turn acknowledges it and messages OpenCode by name,
// with no context, in one call. A refusal names the sender as S5 words it,
// even when the wake prompt's title rule names no one.
func TestReplyOnlyWokenTurnMessagesItsSenderByName(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("c", 48)
	state, err := hostWakeReceipt(ctx, "oa-claude-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	note := wire.Message{Header: wire.Header{MessageID: "n1", From: "app:oa-opencode-integration", FromContext: "chat-opencode", To: "app:oa-claude-integration", Context: chat,
		Kind: wire.KindNote, ContextID: "thread-1", ExpiresUnixMs: time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()}, IdempotencyKey: "k1", Body: "wake note"}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Wake: "0001", Headers: []wire.Header{note.Header}}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-claude-integration", instance: "owned", contextName: chat,
		native: func(context.Context) (nativeMessages, error) { return probe, nil }, adapter: new(messagesAdapter), replyOnly: new(gateway.ReplyOnlyTurn),
		decideFullTools: func(context.Context, string) (rightswire.Decision, error) {
			return rightswire.Decision{Outcome: rightswire.DecisionOutcomeNotGranted}, nil
		}}
	b.useWakeState(state)
	key := strings.Repeat("ef", 16)
	b.adapter.present(key)
	watched, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: "0001"})
	if err != nil || watched.WakeTicket == "" || watched.ReplyOnlySender != "OpenCode" {
		t.Fatal("the reservation", watched.WakeTicket, watched.ReplyOnlySender, err)
	}
	client := replyOnlyServer(t, ctx, b)
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		out, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{note}}
	if out := call(gateway.ToolMessagesWait, map[string]any{"wake_ticket": watched.WakeTicket, "wait_ms": 0}); out.IsError {
		t.Fatal(toolText(out))
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage}
	if out := call(gateway.ToolMessagesReply, map[string]any{"message_id": "n1", "body": "ack wake note"}); out.IsError || probe.replyID != "n1" {
		t.Fatal("the acknowledgement", toolText(out))
	}
	probe.prepareResult = wire.PrepareResult{Outcome: wire.OutcomePage, SendRequest: &wire.SendRequest{To: "app:oa-opencode-integration", Context: "chat-opencode", Kind: wire.KindNote,
		Body: "follow-up", IdempotencyKey: "p1", ExpiresUnixMs: time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()}}
	if out := call(gateway.ToolMessagesSend, map[string]any{"receiver": "OpenCode", "body": "follow-up"}); out.IsError || probe.request.To != "app:oa-opencode-integration" || probe.prepareRequest.Context != "chat-opencode" {
		t.Fatal("the woken turn's message to its sender", toolText(out), probe.request, probe.prepareRequest)
	}
	want := "This turn was started by a message from OpenCode. Ask the person to allow more for tasks from that chat. Call oa_messages_request_full_tools to ask. If that cannot change this, end your turn and tell the person."
	if out := call(gateway.ToolMessagesSend, map[string]any{"receiver": "Codex", "body": "x"}); !out.IsError || toolText(out) != want {
		t.Fatal("the refusal does not name the sender", toolText(out))
	}
}
