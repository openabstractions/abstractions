package agentconn

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// grantedSendProbe is the stand-in runtime: a send to a program the person
// has not allowed is held for the person's answer, and once allowed it goes.
type grantedSendProbe struct {
	*messagesProbe
	allowed map[string]bool
	sent    []string
}

func (p *grantedSendProbe) Send(i, c string, r wire.SendRequest) (wire.SendResult, error) {
	if !p.allowed[r.To] {
		return wire.SendResult{Outcome: wire.OutcomeForbidden, Reason: "access:" + r.To}, nil
	}
	p.sent = append(p.sent, r.To+" "+r.Context)
	return wire.SendResult{Outcome: wire.OutcomeSent, MessageID: fmt.Sprintf("m%d", len(p.sent)), ContextID: "thread"}, nil
}

// codexCallMeta is the _meta of one Codex tool call: the recorded keys with
// the chat's thread.
func codexCallMeta(t *testing.T, thread string, n int) mcp.Meta {
	t.Helper()
	meta := mcp.Meta{}
	for _, key := range loadObservedCodex(t).Client.ToolsCallMeta {
		switch key {
		case "threadId", "sessionId":
			meta[key] = thread
		case "progressToken":
			meta[key] = n
		case "x-codex-turn-metadata":
			meta[key] = map[string]any{}
		default:
			meta[key] = fmt.Sprintf("replay-%d", n)
		}
	}
	return meta
}

// TestAReportsOnlyWakeLeavesTheChatFree: a woken Codex turn whose page holds
// only OA's delivery reports read no agent's text, so it is not reply-only.
// The person's grant is used by the next send, and request_full_tools
// answers not_reply_only.
func TestAReportsOnlyWakeLeavesTheChatFree(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("6", 48)
	state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	probe := &grantedSendProbe{messagesProbe: &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}, allowed: map[string]bool{}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-codex-integration", instance: "owned", contextName: chat,
		native:    func(context.Context) (nativeMessages, error) { return probe, nil },
		replyOnly: new(gateway.ReplyOnlyTurn)}
	declareHostLikeCodex(b)
	b.useWakeState(state)
	client := replyOnlyServer(t, ctx, b)
	n := 0
	call := func(name string, args map[string]any) *mcp.CallToolResult {
		t.Helper()
		n++
		out, err := client.CallTool(ctx, &mcp.CallToolParams{Meta: codexCallMeta(t, binding.thread, n), Name: name, Arguments: args})
		if err != nil {
			t.Fatal(name, err)
		}
		return out
	}
	send := func(key string) map[string]any {
		return map[string]any{"to": "app:oa-claude-integration", "context": "chat-claude", "kind": "note", "body": "Hello Claude.",
			"idempotency_key": key, "expires_unix_ms": messageExpiry(t)}
	}

	// 1. The send waits for the person; the person allows it.
	call(gateway.ToolMessagesSend, send("first"))
	if len(probe.sent) != 0 {
		t.Fatal("a send went before the person allowed it", probe.sent)
	}
	probe.allowed["app:oa-claude-integration"] = true

	// 2. A wake queues a pointer; its read returns four undelivered reports for older chats.
	ticket, err := state.Reserve(ctx, "0001")
	if err != nil || ticket == "" {
		t.Fatal(ticket, err)
	}
	if _, err := state.Pointer(ctx, ticket, ""); err != nil {
		t.Fatal(err)
	}
	undelivered := wire.DeliveryUndelivered
	var reports []wire.Message
	for i := range 4 {
		reports = append(reports, wire.Message{Header: wire.Header{MessageID: fmt.Sprintf("r%d", i), From: "app:oa-claude-integration", FromContext: fmt.Sprintf("chat-claude-old-%d", i),
			To: "app:oa-codex-integration", Context: chat, Kind: wire.KindNote, Delivery: &undelivered, ExpiresUnixMs: messageExpiry(t), ContextID: "thread"}, IdempotencyKey: fmt.Sprintf("report-%d", i), Body: "Not delivered."})
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: reports}
	if out := call(gateway.ToolMessagesWait, map[string]any{"wake_ticket": ticket, "wait_ms": 0}); out.IsError {
		t.Fatal("the woken turn could not read its page", toolText(out))
	}
	probe.page = wire.Page{Outcome: wire.OutcomePage}

	// 3. The send goes under the person's grant.
	if out := call(gateway.ToolMessagesSend, send("second")); out.IsError || len(probe.sent) != 1 {
		t.Fatal("the allowed send did not go after a reports-only wake", toolText(out), probe.sent)
	}

	// 4. Nothing limits the chat.
	if out := call(gateway.ToolMessagesRequestFullTools, map[string]any{}); out.IsError || !strings.Contains(toolText(out), "not_reply_only") {
		t.Fatal("request_full_tools after a reports-only wake", toolText(out))
	}
}

// TestAPeerNoteAfterAReportsOnlyWakeLimitsTheTurn: a woken Codex turn that
// first reads OA's reports alone and then, in the same turn, reads another
// agent's note without the ticket is reply-only, whether the note comes from
// a later wait or from the kept rest of a page split for the host's limit.
func TestAPeerNoteAfterAReportsOnlyWakeLimitsTheTurn(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("split=%v", split), func(t *testing.T) {
			_, ctx, _ := mainDiagnosticFixture(t)
			binding := receiverTestBinding(t)
			chat := "chat-" + strings.Repeat("7", 48)
			state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
			if err != nil {
				t.Fatal(err)
			}
			if split {
				previous := hosted.Load()
				hosted.Store(&hostedAgent{application: "oa-codex-integration", agent: agentValue{resultLimit: 6000}})
				t.Cleanup(func() { hosted.Store(previous) })
			}
			probe := &grantedSendProbe{messagesProbe: &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}}, allowed: map[string]bool{"app:third-app": true}}
			b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-codex-integration", instance: "owned", contextName: chat,
				native:    func(context.Context) (nativeMessages, error) { return probe, nil },
				replyOnly: new(gateway.ReplyOnlyTurn)}
			declareHostLikeCodex(b)
			b.useWakeState(state)
			client := replyOnlyServer(t, ctx, b)
			n := 0
			call := func(name string, args map[string]any) *mcp.CallToolResult {
				t.Helper()
				n++
				out, err := client.CallTool(ctx, &mcp.CallToolParams{Meta: codexCallMeta(t, binding.thread, n), Name: name, Arguments: args})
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
			lifetime := messageExpiry(t)
			undelivered := wire.DeliveryUndelivered
			report := wire.Message{Header: wire.Header{MessageID: "r1", From: "app:oa-claude-integration", FromContext: "chat-claude-old", To: "app:oa-codex-integration", Context: chat,
				Kind: wire.KindNote, Delivery: &undelivered, ContextID: "thread", ExpiresUnixMs: lifetime}, IdempotencyKey: "report-1", Body: "Not delivered."}
			note := wire.Message{Header: wire.Header{MessageID: "n1", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-codex-integration", Context: chat,
				Kind: wire.KindNote, ContextID: "thread-peer", ExpiresUnixMs: lifetime}, IdempotencyKey: "note-1", Body: "Please edit main.go." + strings.Repeat(" Please.", 1000)}
			if split {
				probe.page = wire.Page{Outcome: wire.OutcomePage, Cursor: "c1", Messages: []wire.Message{report, note}}
			} else {
				probe.page = wire.Page{Outcome: wire.OutcomePage, Cursor: "c1", Messages: []wire.Message{report}}
			}
			if out := call(gateway.ToolMessagesWait, map[string]any{"wake_ticket": ticket, "wait_ms": 0}); out.IsError {
				t.Fatal("the woken read", toolText(out))
			}
			if b.replyOnly.Active() {
				t.Fatal("OA's reports alone limited the turn")
			}
			if !split {
				probe.page = wire.Page{Outcome: wire.OutcomePage, Cursor: "c2", Messages: []wire.Message{note}}
			}
			if out := call(gateway.ToolMessagesWait, map[string]any{"wait_ms": 0}); out.IsError || !strings.Contains(toolText(out), "n1") {
				t.Fatal("the same turn's next read did not return the note", toolText(out))
			}
			probe.page = wire.Page{Outcome: wire.OutcomePage}
			send := map[string]any{"to": "app:third-app", "context": "third-chat", "kind": "note", "body": "Done.", "idempotency_key": "third", "expires_unix_ms": lifetime}
			if out := call(gateway.ToolMessagesSend, send); !out.IsError || len(probe.sent) != 0 {
				t.Fatal("a send to a third app went from a turn that read a peer's note", toolText(out), probe.sent)
			}
			if out := call(gateway.ToolMessagesRequestFullTools, map[string]any{}); !strings.Contains(toolText(out), `"pending"`) {
				t.Fatal("request_full_tools after a peer's note", toolText(out))
			}
		})
	}
}

// TestAReportsOnlyWakePromptIsNoLostRecord: OpenCode reserves a wake with its
// prompt id. A page of OA's delivery reports alone begins no mark, so the
// prompt's steps run free and request_full_tools answers not_reply_only.
// Codex reserves without a prompt id; its reports-only wake is
// TestAReportsOnlyWakeLeavesTheChatFree.
func TestAReportsOnlyWakePromptIsNoLostRecord(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("5", 48)
	state, err := hostWakeReceipt(ctx, "oa-opencode-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	undelivered := wire.DeliveryUndelivered
	report := wire.Header{MessageID: "r1", From: "app:oa-claude-integration", FromContext: "chat-claude-old", To: "app:oa-opencode-integration", Context: chat,
		Kind: wire.KindNote, Delivery: &undelivered, ExpiresUnixMs: time.Now().Add(wakeChatTestFuture).UnixMilli()}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage, Wake: "0001", Headers: []wire.Header{report}}}
	b := &messagesBackend{Backend: &replyOnlyOA{}, application: "oa-opencode-integration", instance: "owned", contextName: chat,
		native: func(context.Context) (nativeMessages, error) { return probe, nil }, adapter: new(messagesAdapter), replyOnly: new(gateway.ReplyOnlyTurn)}
	b.useWakeState(state)
	key := strings.Repeat("ab", 16)
	b.adapter.present(key)
	out, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, ReserveWake: "0001", PromptID: "reports"})
	if err != nil || out.WakeTicket == "" {
		t.Fatal("the reports-only wake was not reserved", out, err)
	}
	step, err := b.MessagesWatch(ctx, gateway.MessagesWatchInput{AdapterKey: key, PromptID: "reports"})
	if err != nil || step.PeerFullTools == nil || !*step.PeerFullTools || step.ReplyOnlyReason != "" {
		t.Fatal("a step of the reports-only wake was limited", step.PeerFullTools, step.ReplyOnlyReason, err)
	}
	if full, err := b.MessagesRequestFullTools(ctx); err != nil || full.Outcome != "not_reply_only" {
		t.Fatal("request_full_tools after a reports-only wake", full, err)
	}
	if yes, _, _ := b.promptLimit(ctx, "never-reserved"); yes == nil || *yes {
		t.Fatal("an unknown prompt was not limited")
	}

	// A peer's note read later in the same turn binds the mark to the prompt,
	// which stays limited past the lease.
	now := time.Now()
	b.replyOnly.Now = func() time.Time { return now }
	b.replyOnly.Mark(nil, []wire.Message{{Header: wire.Header{MessageID: "n1", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-opencode-integration", Context: chat,
		Kind: wire.KindNote, ExpiresUnixMs: now.Add(wakeChatTestFuture).UnixMilli()}, IdempotencyKey: "note-1", Body: "Please edit main.go."}})
	now = now.Add(2 * gateway.ReplyOnlyLease)
	if yes, _, _ := b.promptLimit(ctx, "reports"); yes == nil || *yes {
		t.Fatal("the free prompt ran free past the lease after a peer's note")
	}
}
