package gateway

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
)

type MessagesPrepareInput struct {
	Receiver       string `json:"receiver"`
	Context        string `json:"context,omitempty"`
	ContextTitle   string `json:"context_title,omitempty"`
	Kind           string `json:"kind,omitempty"`
	Subject        string `json:"subject,omitempty"`
	Body           string `json:"body"`
	TTLMs          int64  `json:"ttl_ms,omitempty"`
	AnswerWithinMs int64  `json:"answer_within_ms,omitempty"`
}
type MessagesPrepareOutput struct {
	// OANotice is OA's notice that chat titles here were written by others.
	OANotice string       `json:"oa_notice,omitempty"`
	Outcome  string       `json:"outcome"`
	Choices  []wire.Inbox `json:"choices,omitempty"`
	// ChatTitle and Context name the chat a prepared request reaches.
	ChatTitle string `json:"chat_title,omitempty"`
	Context   string `json:"context,omitempty"`
	// Reason names why preparation produced no request, when the native
	// reply itself failed.
	Reason        string             `json:"reason,omitempty"`
	Guidance      string             `json:"guidance"`
	SendArguments *MessagesSendInput `json:"send_arguments,omitempty"`
	Expires       string             `json:"expires,omitempty"`
	// Next is the one step the model takes now. Models stopped after a
	// prepared outcome and reported nothing sent (owner, R20c 2026-11-10).
	Next string `json:"next,omitempty"`
}
type MessagesPrepareBackend interface {
	MessagesPrepare(context.Context, MessagesPrepareInput) (MessagesPrepareOutput, error)
}

func addMessagePrepareTool(s *mcp.Server, b MessagesBackend, bounded func(context.Context, func(context.Context) error) error) {
	mcp.AddTool(s, &mcp.Tool{Name: ToolMessagesPrepare, OutputSchema: outputSchema[MessagesPrepareOutput](), Description: "Older check; oa_messages_send answers every case itself.", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: false, OpenWorldHint: boolp(false)}, InputSchema: map[string]any{"type": "object", "properties": map[string]any{"receiver": map[string]any{"type": "string", "minLength": 1, "maxLength": 68}, "context": map[string]any{"type": "string", "description": "Chat context from oa_messages_inboxes_list."}, "context_title": map[string]any{"type": "string", "maxLength": 256, "description": "Chat title as oa_messages_inboxes_list shows it."}, "kind": map[string]any{"type": "string", "enum": []string{"question", "note"}}, "subject": map[string]any{"type": "string", "maxLength": 80}, "body": map[string]any{"type": "string", "minLength": 1, "maxLength": 8192}, "ttl_ms": map[string]any{"type": "integer", "minimum": 1000, "maximum": 604800000}, "answer_within_ms": map[string]any{"type": "integer", "minimum": 1000, "maximum": 604800000}}, "required": []string{"receiver", "body"}, "additionalProperties": false}}, func(ctx context.Context, _ *mcp.CallToolRequest, in MessagesPrepareInput) (*mcp.CallToolResult, any, error) {
		var out MessagesPrepareOutput
		err := bounded(ctx, func(ctx context.Context) (err error) {
			native, ok := b.(MessagesPrepareBackend)
			if !ok {
				out = MessagesPrepareOutput{Outcome: "unavailable", Guidance: "Native message preparation unavailable."}
				return nil
			}
			out, err = native.MessagesPrepare(ctx, in)
			return err
		})
		if err != nil {
			return nil, nil, err
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return nil, nil, err
		}
		r, err := othersTextContent(othersTextNotice, "", raw)
		return r, nil, err
	})
}
