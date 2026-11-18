package agentconn

import (
	"context"
	"encoding/json"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	asksclient "github.com/openabstractions/abstraction-asks/go/client"
	"github.com/openabstractions/abstraction-asks/go/heldaction"
)

// toolChatHeldAction is a host piece's private tool for a tool call its host
// stopped for permission. Only the host piece holds the chat's adapter key,
// so a model cannot call it; the model still sees it in tools/list, as it
// sees oa_chat_start. The key travels only in the host piece's own calls and
// never in chat or tool output.
const toolChatHeldAction = "oa_chat_held_action"

// lazyChoices resolves the application@2 client on every call, so a
// restarted runtime is reached again.
type lazyChoices struct {
	resolve func(context.Context) (*asksclient.ChoiceClient, error)
}

func (l lazyChoices) AskActionApprovalContext(ctx context.Context, ref wire.RequestRef, until int64, a wire.ActionApproval) (wire.ChoiceObservation, error) {
	c, err := l.resolve(ctx)
	if err != nil {
		return wire.ChoiceObservation{}, err
	}
	return c.AskActionApprovalContext(ctx, ref, until, a)
}
func (l lazyChoices) ObserveContext(ctx context.Context, ref wire.RequestRef, waitMS int64) (wire.ChoiceObservation, error) {
	c, err := l.resolve(ctx)
	if err != nil {
		return wire.ChoiceObservation{}, err
	}
	return c.ObserveContext(ctx, ref, waitMS)
}
func (l lazyChoices) AcknowledgeContext(ctx context.Context, ref wire.RequestRef, answer wire.ChoiceAnswer) (wire.ChoiceAcknowledgement, error) {
	c, err := l.resolve(ctx)
	if err != nil {
		return wire.ChoiceAcknowledgement{}, err
	}
	return c.AcknowledgeContext(ctx, ref, answer)
}
func (l lazyChoices) DismissContext(ctx context.Context, ref wire.RequestRef) (wire.ChoiceDecision, error) {
	c, err := l.resolve(ctx)
	if err != nil {
		return wire.ChoiceDecision{}, err
	}
	return c.DismissContext(ctx, ref)
}

// hostHeldActionInput is one host piece call: ask raises the stopped call,
// watch waits for a decision, settle reports the reply was posted, dismiss
// withdraws it and waiting lists what the helper holds.
type hostHeldActionInput struct {
	AdapterKey string   `json:"adapter_key"`
	Op         string   `json:"op"`
	ID         string   `json:"id,omitempty"`
	Kind       string   `json:"kind,omitempty"`
	Tool       string   `json:"tool,omitempty"`
	Targets    []string `json:"targets,omitempty"`
	Call       string   `json:"call,omitempty"`
	Subagent   bool     `json:"subagent,omitempty"`
	WaitMS     int64    `json:"wait_ms,omitempty"`
}

// addHostHeldActionTool serves toolChatHeldAction for chat: the call must
// carry the chat's latched adapter key, and the approval is raised for the
// chat's open receiver.
func addHostHeldActionTool(server *mcp.Server, chat *hostChatBinding) {
	key := map[string]any{"type": "string", "pattern": messagesAdapterKeyPattern.String()}
	props := map[string]any{"adapter_key": key, "op": map[string]any{"type": "string", "enum": []string{"ask", "watch", "settle", "dismiss", "waiting"}},
		"id": map[string]any{"type": "string", "maxLength": 128}, "kind": map[string]any{"type": "string", "maxLength": 64},
		"tool": map[string]any{"type": "string", "maxLength": 80}, "targets": map[string]any{"type": "array", "maxItems": 16, "items": map[string]any{"type": "string", "maxLength": 4096}},
		"call": map[string]any{"type": "string", "maxLength": 16384}, "subagent": map[string]any{"type": "boolean"}, "wait_ms": map[string]any{"type": "integer", "minimum": 0, "maximum": 25000}}
	server.AddTool(&mcp.Tool{Name: toolChatHeldAction, Description: "Called by the agent program when it stops a tool call for permission. Internal to the host piece.", InputSchema: map[string]any{"type": "object", "properties": props, "required": []string{"adapter_key", "op"}, "additionalProperties": false}},
		func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			reply := func(fields map[string]any, failed bool) (*mcp.CallToolResult, error) {
				raw, _ := json.Marshal(fields)
				return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
			}
			// While the connection is not admitted, the call answers the
			// typed state of its admission and reaches nothing, as every
			// other tool does. An open chat whose admission is being made
			// or confirmed waits within the call first, as oa_chat_start does.
			if open := chat.openReceiver(); open != nil {
				wait, until := agentAdmissionUntil(call)
				if chatReceivingPresence(wait, open) != nil {
					open.status.admission.Await(wait, until)
				}
				if chatReceivingPresence(wait, open) != nil {
					return hostChatAdmissionAnswer(open), nil
				}
			} else if chat.b != nil {
				if state, _ := chat.b.NativeToolUnavailable(); state != "" {
					return hostChatAdmissionAnswer(chat.b), nil
				}
			}

			var in hostHeldActionInput
			adapter := chat.adapter()

			if request.Params == nil || json.Unmarshal(request.Params.Arguments, &in) != nil || !adapter.latched() || !adapter.admits(in.AdapterKey, true) {
				return reply(map[string]any{"outcome": "invalid"}, true)
			}
			b := chat.openReceiver()
			if b == nil || b.heldActions == nil {
				return reply(map[string]any{"outcome": "unavailable"}, true)
			}
			h := b.heldActions
			var verdict heldaction.Verdict
			var err error
			switch in.Op {
			case "ask":
				// A kind this helper does not know stays with the app's own
				// dialog, where the person answers it.
				kind, known := wire.ParseActionApprovalKind(in.Kind)
				if !known {
					return reply(map[string]any{"outcome": "invalid"}, true)
				}
				action := wire.ActionApproval{Kind: kind, Tool: in.Tool, Targets: in.Targets, Call: in.Call, Context: b.contextName, Subagent: in.Subagent}
				if action.Targets == nil {
					action.Targets = []string{}
				}
				verdict, err = h.Ask(call, in.ID, action)
			case "watch":
				verdict, err = h.Watch(call, in.ID, in.WaitMS)
			case "settle":
				err = h.Settle(call, in.ID)
			case "dismiss":
				err = h.Dismiss(call, in.ID)
			case "waiting":
				return reply(map[string]any{"outcome": "ok", "ids": h.Waiting()}, false)
			default:
				return reply(map[string]any{"outcome": "invalid"}, true)
			}
			if err != nil {
				log.Printf("asks: held action %s %s in chat %s did not reach OpenAbstractions: %v", in.Op, in.ID, b.contextName, err)
				return reply(map[string]any{"outcome": "unavailable"}, true)
			}
			fields := map[string]any{"outcome": "ok"}
			if verdict != "" {
				fields["verdict"] = string(verdict)
			}
			if verdict == heldaction.Refuse {
				fields["message"] = heldaction.RefuseMessage
			}
			return reply(fields, false)
		})
}
