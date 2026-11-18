package gateway

import (
	"context"
	"encoding/json"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This development adapter exposes only the already admitted connection's
// headers observation. It supplies no caller-selected association or body view.
type MessagesWatchInput struct {
	Revision string `json:"revision,omitempty"`
	WaitMs   int64  `json:"wait_ms"`
	// AdapterKey is the key the host adapter registered for this connection
	// before any model turn. Turn always requires it; ReserveWake and
	// WakeTicket require it once one is registered (AB-1s F2).
	AdapterKey  string `json:"adapter_key,omitempty"`
	ReserveWake string `json:"reserve_wake,omitempty"`
	// ReserveApproval is the approval_wake the adapter is about to start a
	// turn for. The connection records it, so that approval wakes this
	// chat once, and tells the runtime the turn is OpenAbstractions' own.
	ReserveApproval string `json:"reserve_approval,omitempty"`
	WakeTicket      string `json:"wake_ticket,omitempty"`
	// PromptID is the host step's prompt id. When set, the answer reports
	// whether that prompt's turn is limited, with the reason; a step for a
	// person's prompt is allowed.
	PromptID string `json:"prompt_id,omitempty"`
	// Health is an untrusted diagnostic claim about this connection's host
	// observer. It supplies no target, permission or receiving readiness.
	Health string `json:"health,omitempty"`
	// Turn is the adapter's turn signal: "ended" when the host turn ended,
	// "person" when a person's turn began. Either ends this inbox's woken
	// turn chain; it clears nothing of another inbox.
	Turn string `json:"turn,omitempty"`
}

// MessagesWatchResult combines the generated native header page with
// adapter custody, health and action approval metadata.
type MessagesWatchResult struct {
	wire.Page
	WatchMetadata
}

// WatchMetadata belongs to the adapter rather than the native page.
type WatchMetadata struct {
	Context     string `json:"context"`
	WakeTicket  string `json:"wake_ticket,omitempty"`
	WakeSender  string `json:"wake_sender,omitempty"`
	WakePointer string `json:"wake_pointer,omitempty"`
	// ApprovalWake names one action approval this chat is told of and was
	// not woken for yet; ActionApprovals counts the approvals it is told of.
	ApprovalWake    string `json:"approval_wake,omitempty"`
	ActionApprovals *int64 `json:"action_approvals,omitempty"`
	// PeerFullTools is present while a turn another agent's message started is
	// marked reply-only: true when the person allowed full tool use for every
	// sender of that turn (S5 ruling, 2026-11-22). It grants nothing itself.
	PeerFullTools *bool `json:"peer_full_tools,omitempty"`
	// ReplyOnlySender names the turn's first sender in a reply-only refusal,
	// as OA's own refusal names it, while PeerFullTools is present. It is
	// display text from OA's registration of the sender, never peer text.
	ReplyOnlySender string `json:"reply_only_sender,omitempty"`
	// ReplyOnlyReason is the complete refusal for a limited prompt step.
	ReplyOnlyReason string `json:"reply_only_reason,omitempty"`
	Reason          string `json:"reason,omitempty"`
	HealthSupported bool   `json:"health_supported,omitempty"`
}

func (out MessagesWatchResult) MarshalJSON() ([]byte, error) {
	// Encode just the native summary. In particular, no native cursor or
	// content can cross this adapter even if present in the source page.
	page := out.Page
	interrupt := watchInterrupt(page.Headers)
	page.Cursor, page.Headers, page.Messages = "", nil, nil
	fields := map[string]json.RawMessage{
		"pending_until_unix_ms": json.RawMessage("0"),
		"reply_until_unix_ms":   json.RawMessage("0"),
		"wake":                  json.RawMessage(`""`),
	}
	if err := json.Unmarshal(wire.EncodePage(&page), &fields); err != nil {
		return nil, err
	}
	delete(fields, "cursor")
	delete(fields, "headers")
	delete(fields, "messages")
	extra, err := json.Marshal(out.WatchMetadata)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(extra, &fields); err != nil {
		return nil, err
	}
	if interrupt != "" {
		fields["interrupt"], _ = json.Marshal(interrupt)
	}
	return json.Marshal(fields)
}

// watchInterrupt is the message id of the newest unread interrupt record of
// the messages service in the page's headers, or "". The runtime writes one
// only for an urgent message whose sender holds the person's interrupt rule
// for this chat's app; the host piece then ends the chat's running turn
// through its program's own stop.
func watchInterrupt(headers []wire.Header) string {
	id := ""
	for _, h := range headers {
		if h.Event != nil && h.Event.Service == "abstraction.facade/messages" && h.Event.State == "interrupt" {
			id = h.Event.Subject
		}
	}
	return id
}

func messagesWatchOutputSchema() map[string]any {
	properties := map[string]any{}
	for _, field := range []string{"outcome", "context", "revision", "wake", "wake_ticket", "wake_sender", "wake_pointer", "reason"} {
		properties[field] = map[string]any{"type": "string"}
	}
	for _, field := range []string{"pending_until_unix_ms", "reply_until_unix_ms"} {
		properties[field] = map[string]any{"type": "integer"}
	}
	for _, field := range []string{"unread", "pending_questions", "oldest_unread_unix_ms", "newest_unread_unix_ms"} {
		properties[field] = map[string]any{"type": []string{"null", "integer"}}
	}
	properties["oldest_wake"] = map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	properties["awaited_replies"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 50}
	properties["health_supported"] = map[string]any{"type": "boolean"}
	properties["peer_full_tools"] = map[string]any{"type": "boolean"}
	properties["reply_only_sender"] = map[string]any{"type": "string"}
	properties["reply_only_reason"] = map[string]any{"type": "string"}
	properties["interrupt"] = map[string]any{"type": "string", "maxLength": 128, "description": "An urgent message's id: end the chat's running turn through the program's own stop."}
	return map[string]any{"type": "object", "properties": properties,
		"required":             []string{"outcome", "context", "revision", "pending_until_unix_ms", "reply_until_unix_ms", "wake"},
		"additionalProperties": false}
}

type MessagesWatchBackend interface {
	MessagesWatch(context.Context, MessagesWatchInput) (MessagesWatchResult, error)
}

func addMessagesWatch(s *mcp.Server, b MessagesWatchBackend, bounded func(context.Context, func(context.Context) error) error) {
	mcp.AddTool(s, &mcp.Tool{Name: ToolMessagesWatch, Description: "For this agent program's OpenAbstractions plugin: unread counts used to wake the chat. A chat reads its messages with oa_messages_read.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolp(false), IdempotentHint: true, OpenWorldHint: boolp(false)}, InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"revision": map[string]any{"type": "string", "maxLength": 256}, "wait_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": maxWatchWaitMs, "description": "Longest wait. Past 25000 the call answers when the page or its Asks keys change, or when the wait ends."}, "adapter_key": map[string]any{"type": "string", "pattern": "^[0-9a-f]{32}$", "description": "Host adapter key."}, "reserve_wake": map[string]any{"type": "string", "maxLength": 128, "description": "Wake key to reserve; needs adapter_key."}, "wake_ticket": map[string]any{"type": "string", "maxLength": 64, "description": "Reservation to refresh; needs adapter_key."}, "reserve_approval": map[string]any{"type": "string", "maxLength": 128, "description": "Approval this chat starts a turn for; needs adapter_key."}, "prompt_id": map[string]any{"type": "string", "maxLength": 128, "description": "Host prompt id whose step is asking the reply-only limit."}, "health": map[string]any{"type": "string", "enum": []string{"watching", "recovering", "stopped_forbidden", "stopped_protocol", "stopped_context", "paused"}}, "turn": map[string]any{"type": "string", "enum": []string{"ended", "person", "waiting", "working"}, "description": "Turn change; waiting and working state that the chat asks the person, or goes on after the answer; needs adapter_key."}}, "required": []string{"wait_ms"}, "additionalProperties": false,
	}, OutputSchema: messagesWatchOutputSchema()}, func(ctx context.Context, _ *mcp.CallToolRequest, in MessagesWatchInput) (r *mcp.CallToolResult, _ any, err error) {
		if wait := time.Duration(in.WaitMs) * time.Millisecond; wait > watchNativeWait {
			ctx = withBoundedBudget(ctx, wait+callStartRoom)
		}
		err = bounded(ctx, func(ctx context.Context) error {
			out, e := b.MessagesWatch(ctx, in)
			if e != nil {
				return e
			}
			raw, e := json.Marshal(out)
			if e != nil {
				return e
			}
			r = messageEncodedContent(raw)
			return nil
		})
		return
	})
}

// maxWatchWaitMs is the longest wait_ms oa_messages_watch takes, one day.
const maxWatchWaitMs = 86_400_000

// watchNativeWait is the longest wait one native headers Wait holds; a longer
// watch parks until a change.
const watchNativeWait = 25 * time.Second
