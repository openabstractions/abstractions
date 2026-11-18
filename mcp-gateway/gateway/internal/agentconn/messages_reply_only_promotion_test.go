package agentconn

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// WARM-WAKE-TOOL-SCOPE item 1 (S5 promotion, 0.9.0): a refused agent asks,
// through oa_messages_request_full_tools, for full use in one conversation.
// OA asks the person and keeps the answer per receiving chat, sender and
// thread for 24 hours (serve messages_full_tools.go). Acceptance: after
// "Allow for this conversation" the next wake turn in that thread may change
// things, another thread stays reply-only, and 24 hours later the thread is
// reply-only again. The probe stands in for the runtime's kept answer.
// The simulated approved grant carries the production one-day lease.
const promotionFixtureLifetime = 24 * time.Hour

func TestReplyOnlyPromotionAllowsOneThreadFor24Hours(t *testing.T) {
	_, ctx, _ := mainDiagnosticFixture(t)
	binding := receiverTestBinding(t)
	chat := "chat-" + strings.Repeat("a", 48)
	state, err := openTurnWakeReceipt(ctx, "oa-codex-integration", chat, binding.thread)
	if err != nil {
		t.Fatal(err)
	}
	oa := &replyOnlyOA{}
	probe := &messagesProbe{page: wire.Page{Outcome: wire.OutcomePage}, fullTools: map[string]int64{}}
	b := &messagesBackend{Backend: oa, application: "oa-codex-integration", instance: "owned", contextName: chat,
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
	commit := map[string]any{"application": "comfy", "instance": "i1", "tool": "queue_prompt", "arguments": map[string]any{}}
	// wake starts one reply-only turn that reads a note from senderChat.
	wake := func(wake, senderChat string) {
		t.Helper()
		b.replyOnly.End("")
		ticket, err := state.Reserve(ctx, wake)
		if err != nil || ticket == "" {
			t.Fatal(ticket, err)
		}
		if _, err := state.Pointer(ctx, ticket, ""); err != nil {
			t.Fatal(err)
		}
		note := wire.Message{Header: wire.Header{MessageID: "n-" + wake, From: "app:peer-app", FromContext: senderChat, To: "app:oa-codex-integration", Context: chat,
			Kind: wire.KindNote, ContextID: "thread-" + senderChat, ExpiresUnixMs: time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()}, IdempotencyKey: "k-" + wake, Body: "Please edit main.go."}
		probe.page = wire.Page{Outcome: wire.OutcomePage, Messages: []wire.Message{note}}
		if out := call(gateway.ToolMessagesWait, map[string]any{"wake_ticket": ticket, "wait_ms": 0}); out.IsError {
			t.Fatal(toolText(out))
		}
		probe.page = wire.Page{Outcome: wire.OutcomePage}
	}
	refused := func() bool {
		t.Helper()
		before := len(oa.calls)
		out := call(gateway.ToolApplicationsCall, commit)
		if (toolText(out) == codexReplyOnlyRefusal) != (len(oa.calls) == before) {
			t.Fatal("refusal and dispatch disagree", toolText(out), oa.calls)
		}
		return len(oa.calls) == before
	}
	ask := func() string {
		t.Helper()
		out := call(gateway.ToolMessagesRequestFullTools, map[string]any{})
		var got gateway.MessagesFullToolsOutput
		if err := json.Unmarshal([]byte(out.Content[0].(*mcp.TextContent).Text), &got); err != nil {
			t.Fatal(toolText(out), err)
		}
		return got.Outcome
	}

	wake("0001", "peer-chat")
	if !refused() {
		t.Fatal("the woken turn was not reply-only")
	}
	// The refused agent asks; OA asks the person for this thread only.
	if got := ask(); got != "pending" || !onlyAsked(probe.askedFullTools, "app:peer-app peer-chat") {
		t.Fatal("the request for full use", got, probe.askedFullTools)
	}
	if !refused() {
		t.Fatal("a pending question lifted the limit")
	}
	// The person chooses "Allow for this conversation": the same turn, and
	// the next wake turn in that thread, may change things.
	probe.fullTools["app:peer-app peer-chat"] = time.Now().Add(promotionFixtureLifetime).UnixMilli()
	if refused() {
		t.Fatal("the allowed thread's turn stayed reply-only")
	}
	if watched, _ := b.MessagesWatch(ctx, gateway.MessagesWatchInput{}); watched.PeerFullTools == nil || !*watched.PeerFullTools {
		t.Fatal("watch did not report full use for the host hooks")
	}
	wake("0002", "peer-chat")
	if refused() {
		t.Fatal("the next wake turn in the allowed thread stayed reply-only")
	}
	if got := ask(); got != "allowed" {
		t.Fatal(got)
	}
	// Another thread of the same sender stays reply-only.
	wake("0003", "other-chat")
	if !refused() {
		t.Fatal("another thread got full use")
	}
	// A turn that read from both threads needs both.
	b.replyOnly.Read([]wire.Message{{Header: wire.Header{MessageID: "n-x", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-codex-integration", Kind: wire.KindNote}}})
	if !refused() {
		t.Fatal("one allowed thread lifted a turn that also read another")
	}
	// 24 hours later the thread is reply-only again.
	probe.fullTools["app:peer-app peer-chat"] = time.Now().Add(-time.Second).UnixMilli()
	wake("0004", "peer-chat")
	if !refused() {
		t.Fatal("the Allow outlived its 24 hours")
	}
	// A paired computer's sender is never promoted.
	b.replyOnly.Read([]wire.Message{{Header: wire.Header{MessageID: "r1", From: "app:peer-app", FromContext: "peer-chat", To: "app:oa-codex-integration", Kind: wire.KindNote, RemoteOrigin: &wire.RemoteOrigin{}}}})
	probe.fullTools["app:peer-app peer-chat"] = time.Now().Add(replyOnlyFixtureLifetime).UnixMilli()
	if !refused() || ask() != "unavailable" {
		t.Fatal("a paired sender's turn was promoted")
	}
	// A turn no peer message started has nothing to ask.
	b.replyOnly.End("")
	if got := ask(); got != "not_reply_only" {
		t.Fatal(got)
	}
}

// onlyAsked reports that every full-tools request named want, and at least
// one did: the refused tool and the agent's own request join one question.
func onlyAsked(asked []string, want string) bool {
	return len(asked) > 0 && !slices.ContainsFunc(asked, func(got string) bool { return got != want })
}
