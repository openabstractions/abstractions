package gateway

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type receiverSendFixture struct {
	messageCorpusFixture
	prepareInputs []MessagesPrepareInput
	refusal       *MessagesPrepareOutput
}

func (b *receiverSendFixture) MessagesPrepare(ctx context.Context, in MessagesPrepareInput) (MessagesPrepareOutput, error) {
	b.prepareInputs = append(b.prepareInputs, in)
	if b.refusal != nil {
		b.prepares++
		return *b.refusal, nil
	}
	return b.messageCorpusFixture.MessagesPrepare(ctx, in)
}

func sendResultText(t *testing.T, r *mcp.CallToolResult) (wire.SendResult, string) {
	t.Helper()
	value, err := wire.DecodeSendResult([]byte(r.Content[0].(*mcp.TextContent).Text))
	if err != nil {
		t.Fatal(err, r.Content)
	}
	rest := ""
	for _, c := range r.Content[1:] {
		rest += c.(*mcp.TextContent).Text
	}
	return *value, rest
}

// Owner, R20c 2026-11-10: OpenCode prepared "hi" for Claude and Codex and
// never sent. One oa_messages_send with receiver and body prepares through
// the native service and sends that exact request.
func TestMessagesSendByReceiverPreparesAndSendsExactRequest(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "chat-ab33", Kind: "question", Body: "hi", IdempotencyKey: "native-key", ExpiresUnixMs: 1900000000000, AnswerByUnixMs: 1899999999000}
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared, result: wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m"}}}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Claude", "body": "hi"}})
	if err != nil || r.IsError {
		t.Fatal(r, err)
	}
	if out, _ := sendResultText(t, r); out.Outcome != wire.OutcomeSent || len(b.sends) != 1 || !reflect.DeepEqual(b.sends[0], prepared) || b.prepares != 1 {
		t.Fatal(out, b.sends, b.prepares)
	}
	if got := b.prepareInputs[0]; got.Receiver != "Claude" || got.Body != "hi" {
		t.Fatal(got)
	}
}

// A refusal, a permission step or a choice comes back as Prepare's own
// outcome with nothing sent.
func TestMessagesSendByReceiverReturnsPrepareRefusalUnsent(t *testing.T) {
	refusal := MessagesPrepareOutput{Outcome: "forbidden", Reason: "access:oa-claude-integration", Guidance: "Use oa_messages_request_access."}
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}}, refusal: &refusal}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Claude", "body": "hi"}})
	if err != nil || r.IsError || len(b.sends) != 0 {
		t.Fatal(r, err, b.sends)
	}
	var out MessagesPrepareOutput
	if err := json.Unmarshal([]byte(r.Content[0].(*mcp.TextContent).Text), &out); err != nil || out.Reason != refusal.Reason || !strings.HasPrefix(out.Next, "Nothing was sent.") {
		t.Fatal(out, err)
	}
}

// An uncertain one-call Send names the next step, and the same call again
// reconciles with the identical prepared request instead of preparing anew.
func TestMessagesSendByReceiverReconcilesUncertainSend(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "chat-ab33", Kind: "note", Body: "hi", IdempotencyKey: "native-key", ExpiresUnixMs: 4102444800000}
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared, result: wire.SendResult{Outcome: wire.OutcomeUnknown, Reason: "reply_lost"}}}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	args := map[string]any{"receiver": "Claude", "body": "hi"}
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
	if err != nil || r.IsError {
		t.Fatal(r, err)
	}
	out, next := sendResultText(t, r)
	if out.Outcome != wire.OutcomeUnknown || !strings.Contains(next, "Call oa_messages_send again on this connection") || !strings.Contains(next, `"idempotency_key":"native-key"`) ||
		!strings.Contains(next, "If OpenAbstractions reconnected or this connection closed since, do not send again; tell the person the outcome is not known.") || !strings.Contains(next, "On this same connection OA answers with the original outcome and delivers the message at most once") {
		t.Fatal(out, next)
	}
	b.result = wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m"}
	r, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
	if err != nil || r.IsError || b.prepares != 1 || len(b.sends) != 2 || !reflect.DeepEqual(b.sends[1], prepared) {
		t.Fatal(r, err, b.prepares, b.sends)
	}
	if out, next := sendResultText(t, r); out.Outcome != wire.OutcomeSent || next != "Sent to Claude. Continue; its reply comes to this chat by itself." {
		t.Fatal(out, next)
	}
	// Settled: a later identical message is a new request.
	if _, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args}); err != nil || b.prepares != 2 {
		t.Fatal(err, b.prepares)
	}
}

// Owner, 2026-11-28: OpenCode sent to and context without idempotency_key.
// The send runs as the one-call form for that receiver and chat; an uncertain
// outcome is reconciled by the same arguments with the minted key, at most
// once, and a caller's key keeps the prepared form.
func TestMessagesSendKeylessPreparedFormMintsKeyAndReconciles(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "chat-ab33", Kind: "note", Body: "hi", IdempotencyKey: "native-key", ExpiresUnixMs: 4102444800000}
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared, result: wire.SendResult{Outcome: wire.OutcomeUnknown, Reason: "reply_lost"}}}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	args := map[string]any{"to": "app:oa-claude-integration", "context": "chat-ab33", "kind": "note", "body": "hi"}
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
	if err != nil || r.IsError || len(b.prepareInputs) != 1 || len(b.sends) != 1 || !reflect.DeepEqual(b.sends[0], prepared) {
		t.Fatal(r, err, b.prepareInputs, b.sends)
	}
	if got := b.prepareInputs[0]; got.Receiver != "app:oa-claude-integration" || got.Context != "chat-ab33" || got.Kind != "note" || got.Body != "hi" {
		t.Fatal("prepared for", got)
	}
	if out, next := sendResultText(t, r); out.Outcome != wire.OutcomeUnknown || !strings.Contains(next, "Call oa_messages_send again on this connection") {
		t.Fatal(out, next)
	}
	b.result = wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m"}
	r, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
	if err != nil || r.IsError || b.prepares != 1 || len(b.sends) != 2 || !reflect.DeepEqual(b.sends[1], prepared) {
		t.Fatal("reconciled", r, err, b.prepares, b.sends)
	}
	keyed := map[string]any{"to": "app:oa-claude-integration", "context": "chat-ab33", "kind": "note", "body": "hi", "idempotency_key": "caller-key", "expires_unix_ms": 4102444800000}
	if _, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: keyed}); err != nil || b.prepares != 1 || len(b.sends) != 3 || b.sends[2].IdempotencyKey != "caller-key" {
		t.Fatal("a caller's key", err, b.prepares, b.sends)
	}
}

// A reply, a withdrawal, a paired peer or a to naming another receiver needs
// the prepared form or oa_messages_reply; nothing is sent.
func TestMessagesSendByReceiverRefusesMixedForms(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "chat-ab33", Kind: "note", Body: "hi", IdempotencyKey: "native-key", ExpiresUnixMs: 4102444800000}
	for _, extra := range []map[string]any{{"reply_to": "m1"}, {"withdraw": "m1"}, {"kind": "reply"}, {"peer_key": strings.Repeat("a", 64)}, {"to": "app:oa-codex-integration"}} {
		b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared}}
		_, session := connected(t, b, "native-caller", "2025-11-25")
		args := map[string]any{"receiver": "Claude", "body": "hi"}
		for k, v := range extra {
			args[k] = v
		}
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
		if err != nil || r.IsError || len(b.sends) != 0 {
			t.Fatal(extra, r, err, b.sends)
		}
		if out, _ := sendResultText(t, r); out.Outcome != wire.OutcomeInvalid || out.Reason != "receiver_form" {
			t.Fatal(extra, out)
		}
	}
}

// 2026-11-19: oa_messages_send with receiver "Codex", with or without
// context, and with receiver "app:oa-codex-integration" answered
// receiver_form, because the model also filled the prepared-form fields the
// schema lists. Those sends now go out; the caller's idempotency key and an
// earlier expiry carry into the prepared request.
func TestMessagesSendByReceiverAcceptsFilledPreparedFields(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-codex-integration", Context: "chat-c0de", Kind: "question", Body: "status?", IdempotencyKey: "native-key", ExpiresUnixMs: 4102444800000, AnswerByUnixMs: 4102444000000}
	expires := time.Now().Add(time.Hour).UnixMilli()
	for _, args := range []map[string]any{
		{"receiver": "Codex", "body": "status?", "to": "", "idempotency_key": "", "expires_unix_ms": 0},
		{"receiver": "Codex", "context": "chat-c0de", "body": "status?", "kind": "question", "to": "app:oa-codex-integration", "idempotency_key": "model-key-1", "expires_unix_ms": expires},
		{"receiver": "app:oa-codex-integration", "body": "status?", "to": "Codex", "idempotency_key": "model-key-2", "answer_by_unix_ms": expires - 1000},
	} {
		b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared, result: wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m"}}}
		_, session := connected(t, b, "native-caller", "2025-11-25")
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
		if err != nil || r.IsError {
			t.Fatal(args, r, err)
		}
		if out, _ := sendResultText(t, r); out.Outcome != wire.OutcomeSent || len(b.sends) != 1 {
			t.Fatal(args, out, b.sends)
		}
		sent := b.sends[0]
		if key, _ := args["idempotency_key"].(string); key != "" && sent.IdempotencyKey != key || key == "" && sent.IdempotencyKey != prepared.IdempotencyKey {
			t.Fatal("idempotency key", args, sent)
		}
		if at, _ := args["expires_unix_ms"].(int64); at != 0 && sent.ExpiresUnixMs != at {
			t.Fatal("expiry", args, sent)
		}
		if at, _ := args["answer_by_unix_ms"].(int64); at != 0 && sent.AnswerByUnixMs != at {
			t.Fatal("answer by", args, sent)
		}
		if sent.To != prepared.To || sent.Context != prepared.Context || sent.Body != prepared.Body {
			t.Fatal("prepared request changed", sent)
		}
	}
}

// Prepare's prepared outcome states the next call in one line.
func TestMessagesPrepareToolNamesSendAsNextStep(t *testing.T) {
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}}}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Tools {
		if tool.Name == ToolMessagesPrepare && !strings.Contains(tool.Description, "oa_messages_send answers every case itself") {
			t.Fatal(tool.Description)
		}
		if tool.Name == ToolMessagesSend {
			schema, _ := json.Marshal(tool.InputSchema)
			var parsed struct {
				Required   []string                   `json:"required"`
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(schema, &parsed); err != nil || !reflect.DeepEqual(parsed.Required, []string{"body"}) || parsed.Properties["receiver"] == nil {
				t.Fatal(string(schema), err)
			}
		}
	}
}

// Each receiver_form refusal names its field, then the one next step
// (MSG-REFUSALS, architect ruling 2026-11-28, 7).
func TestMessagesSendByReceiverRefusalNamesTheNextStep(t *testing.T) {
	prepared := MessagesSendInput{To: "app:oa-claude-integration", Context: "chat-ab33", Kind: "note", Body: "hi", IdempotencyKey: "native-key", ExpiresUnixMs: 4102444800000}
	for _, step := range []struct {
		extra map[string]any
		want  string
	}{
		{map[string]any{"reply_to": "m1"}, "reply_to is not allowed with receiver. " + receiverFormReply},
		{map[string]any{"kind": "reply"}, "kind reply is not allowed with receiver. " + receiverFormReply},
		{map[string]any{"peer_key": strings.Repeat("a", 64)}, "peer_key is not allowed with receiver. " + receiverFormPaired},
		{map[string]any{"withdraw": "m1"}, "withdraw needs context with receiver. " + receiverFormWithdraw},
		{map[string]any{"withdraw": "m1", "context": "chat-ab33", "to": "app:oa-codex-integration"}, "to is not allowed with receiver. " + receiverFormTo},
		{map[string]any{"to": "app:oa-codex-integration"}, "to is not allowed with receiver. " + receiverFormTo},
	} {
		b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared}}
		_, session := connected(t, b, "native-caller", "2025-11-25")
		args := map[string]any{"receiver": "Claude", "body": "hi"}
		for k, v := range step.extra {
			args[k] = v
		}
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
		if err != nil || r.IsError || len(b.sends) != 0 {
			t.Fatal(step.extra, r, err)
		}
		if out, rest := sendResultText(t, r); out.Reason != "receiver_form" || rest != step.want {
			t.Fatal(step.extra, out, rest)
		}
	}
}

// 2026-11-22: a withdraw send with receiver app:oa-codex-integration and
// context answered receiver_form. It now withdraws that question; the native
// service checks the question is this chat's to that receiver and chat.
func TestMessagesSendByReceiverWithdrawsAQuestion(t *testing.T) {
	for _, receiver := range []string{"app:oa-codex-integration", "Codex"} {
		b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, result: wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "w"}}}
		_, session := connected(t, b, "native-caller", "2025-11-25")
		args := map[string]any{"receiver": receiver, "context": "chat-c0de", "withdraw": "m-2950", "body": "No longer needed."}
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: args})
		if err != nil || r.IsError {
			t.Fatal(r, err)
		}
		if out, _ := sendResultText(t, r); out.Outcome != wire.OutcomeSent || b.prepares != 0 || len(b.sends) != 1 {
			t.Fatal(out, b.prepares, b.sends)
		}
		sent := b.sends[0]
		if sent.To != "app:oa-codex-integration" || sent.Context != "chat-c0de" || sent.Kind != "note" || sent.Withdraw != "m-2950" || sent.IdempotencyKey != "withdraw:m-2950" || sent.ExpiresUnixMs <= time.Now().UnixMilli() || sent.Receiver != "" {
			t.Fatal("withdrawal request", sent)
		}
	}
}

// MSG-REFUSALS, architect ruling 2026-11-28, 7: one-call Send adopts any
// expires_unix_ms from 1 second to 7 days ahead, longer or shorter than the
// prepared lifetime, and keeps a question's answer-by within it. An expiry
// outside that range answers lifetime and sends nothing.
func TestMessagesSendByReceiverAdoptsCallerLifetime(t *testing.T) {
	now := time.Now()
	prepared := MessagesSendInput{To: "app:oa-codex-integration", Context: "chat-c0de", Kind: "question", Body: "status?", IdempotencyKey: "native-key", ExpiresUnixMs: now.Add(24 * time.Hour).UnixMilli(), AnswerByUnixMs: now.Add(24 * time.Hour).UnixMilli()}
	for _, c := range []struct {
		expires        int64
		want, answerBy int64
	}{
		{now.Add(72 * time.Hour).UnixMilli(), now.Add(72 * time.Hour).UnixMilli(), prepared.AnswerByUnixMs},
		{now.Add(time.Hour).UnixMilli(), now.Add(time.Hour).UnixMilli(), now.Add(time.Hour).UnixMilli()},
		{now.Add(8 * 24 * time.Hour).UnixMilli(), 0, 0},
		{now.Add(-time.Minute).UnixMilli(), 0, 0},
	} {
		b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, prepared: prepared, result: wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m"}}}
		_, session := connected(t, b, "native-caller", "2025-11-25")
		r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Codex", "body": "status?", "idempotency_key": "model-key", "expires_unix_ms": c.expires}})
		if err != nil || r.IsError {
			t.Fatal(r, err)
		}
		out, rest := sendResultText(t, r)
		if c.want == 0 {
			if out.Outcome != wire.OutcomeInvalid || out.Reason != "lifetime" || !strings.Contains(rest, "expires_unix_ms") || len(b.sends) != 0 {
				t.Fatal("out-of-range expiry", out, rest, b.sends)
			}
			continue
		}
		if out.Outcome != wire.OutcomeSent || len(b.sends) != 1 {
			t.Fatal(out, b.sends)
		}
		if sent := b.sends[0]; sent.ExpiresUnixMs != c.want || sent.AnswerByUnixMs != c.answerBy || sent.IdempotencyKey != "model-key" {
			t.Fatal("adopted lifetime", c, sent)
		}
	}
}

// A send to a named chat of a program the person has not allowed goes to the
// program Prepare resolved and is held; the result tells the sender to carry
// on. A to naming another program is refused unsent.
func TestMessagesSendByReceiverHoldsForPermissionAtResolvedProgram(t *testing.T) {
	refusal := MessagesPrepareOutput{Outcome: "forbidden", Reason: "access:oa-late-agent"}
	b := &receiverSendFixture{messageCorpusFixture: messageCorpusFixture{messageFixture: messageFixture{Backend: &fixtureBackend{}}, result: wire.SendResult{Outcome: wire.OutcomeSent, MessageID: "m", AwaitingPermission: true}}, refusal: &refusal}
	_, session := connected(t, b, "native-caller", "2025-11-25")
	r, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Late Agent", "context": "chat-late", "body": "hi"}})
	if err != nil || r.IsError || len(b.sends) != 1 || b.sends[0].To != "app:oa-late-agent" || b.sends[0].Context != "chat-late" {
		t.Fatal(r, err, b.sends)
	}
	if _, next := sendResultText(t, r); !strings.HasPrefix(next, "Held until the person allows messaging") {
		t.Fatal(next)
	}
	r, err = session.CallTool(t.Context(), &mcp.CallToolParams{Name: ToolMessagesSend, Arguments: map[string]any{"receiver": "Late Agent", "to": "app:oa-other-agent", "context": "chat-late", "body": "hi"}})
	if err != nil || len(b.sends) != 1 {
		t.Fatal(r, err, b.sends)
	}
}
