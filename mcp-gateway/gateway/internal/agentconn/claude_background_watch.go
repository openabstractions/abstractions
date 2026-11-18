package agentconn

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"
)

type claudeBackgroundHelperKey struct{}
type claudeBackgroundReceiverKey struct{}

func claudeBackgroundTransport(ctx context.Context, transport mcp.Transport) *agentStdio {
	s, _ := ctx.Value(claudeBackgroundHelperKey{}).(*agentStdio)
	if s == nil || !s.Owns(transport) {
		return nil
	}
	s.LockOutput()
	s.claudeBackgroundEnabled = true
	s.UnlockOutput()
	return s
}

func (s *agentStdio) currentClaudeBackgroundRoute() bool {
	return !s.Moved() && !s.ImageMoved()
}

type claudeBackgroundRouteWatch struct {
	id      string
	current func() bool
	cancel  context.CancelFunc
	done    <-chan struct{}
}

func (s *agentStdio) queueClaudeBackground(message handover.RPC) bool {
	if message.Method != "tools/call" {
		return true
	}
	id := handover.ListenKey(message.ID)
	var params struct {
		Name string `json:"name"`
	}
	if id == "" || json.Unmarshal(message.Params, &params) != nil || params.Name != modBackgroundWatchTool {
		return true
	}
	s.LockOutput()
	defer s.UnlockOutput()
	if !s.claudeBackgroundEnabled {
		return true
	}
	if s.claudeBackground != nil && s.claudeBackground.id == id {
		// Only the original request may settle this JSON-RPC ID.
		return false
	}
	if s.claudeBackground != nil || !s.currentClaudeBackgroundRoute() {
		// The host must receive a terminal result even if the old route is
		// occupied. No competing request may enter the native watcher.
		_, _ = s.HostOut().Write(claudeBackgroundUnavailableLine(message.ID))
		return false
	}
	s.claudeBackground = &claudeBackgroundRouteWatch{id: id}
	return true
}

func (s *agentStdio) bindClaudeBackground(current func() bool, cancel context.CancelFunc, done <-chan struct{}) bool {
	s.LockOutput()
	defer s.UnlockOutput()
	watch := s.claudeBackground
	if watch == nil || watch.done != nil || !s.currentClaudeBackgroundRoute() {
		return false
	}
	watch.current, watch.cancel, watch.done = current, cancel, done
	return true
}

func claudeBackgroundUnavailableLine(id json.RawMessage) []byte {
	out, _ := claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
	line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": out})
	return append(line, '\n')
}

// Match the exact old reply while holding the same lock as the route switch.
// An expired occurrence still receives a terminal unavailable result.
func (s *agentStdio) claudeBackgroundReplyLocked(line []byte) []byte {
	watch := s.claudeBackground
	if watch == nil {
		return line
	}
	var message handover.RPC
	if json.Unmarshal(line, &message) != nil || message.Method != "" || handover.ListenKey(message.ID) != watch.id {
		return line
	}
	s.claudeBackground = nil
	if !s.currentClaudeBackgroundRoute() || watch.current == nil || !watch.current() {
		return claudeBackgroundUnavailableLine(message.ID)
	}
	return line
}

type claudeBackgroundWatchInput struct {
	AdapterKey      string `json:"adapter_key"`
	ChildInstance   string `json:"child_instance"`
	SessionID       string `json:"session_id"`
	Revision        string `json:"revision"`
	AsksWake        string `json:"asks_wake"`
	WaitingAsksWake string `json:"waiting_asks_wake"`
}

// The Mod's background watch is a host tool that waits for the host while
// its chat is parked.
const modBackgroundWatchTool = "oa_claude_watch_background"

func decodeClaudeBackgroundWatch(raw json.RawMessage) (claudeBackgroundWatchInput, bool) {
	var input claudeBackgroundWatchInput
	fields, err := claudeConfigObject(raw)
	if err != nil || len(fields) != 6 {
		return input, false
	}
	for _, key := range []string{"adapter_key", "child_instance", "session_id", "revision", "asks_wake", "waiting_asks_wake"} {
		value := fields[key]
		if len(value) == 0 || value[0] != '"' {
			return input, false
		}
	}
	err = json.Unmarshal(raw, &input)
	return input, err == nil && messagesAdapterKeyPattern.MatchString(input.AdapterKey) &&
		input.ChildInstance != "" && len(input.ChildInstance) <= 64 && validHostSessionID(input.SessionID) &&
		len(input.Revision) <= 128 && utf8.ValidString(input.Revision) &&
		validMessageWake(input.AsksWake) && validMessageWake(input.WaitingAsksWake)
}

func claudeBackgroundReply(out gateway.MessagesWatchResult) (*mcp.CallToolResult, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}, nil
}

func claudeBackgroundOutcome(outcome wire.Outcome) gateway.MessagesWatchResult {
	return watchOutcome(outcome)
}

func (b *messagesBackend) addClaudeBackgroundWatch(server *mcp.Server,
	claim func(context.Context, claudeBackgroundWatchInput) (context.Context, func(), bool)) {
	tool := modBackgroundWatchTool
	props := map[string]any{"adapter_key": map[string]any{"type": "string", "pattern": messagesAdapterKeyPattern.String()}}
	for field, limit := range map[string]int{"child_instance": 64, "session_id": 256, "revision": 128, "asks_wake": 128, "waiting_asks_wake": 128} {
		props[field] = map[string]any{"type": "string", "maxLength": limit}
	}
	server.AddTool(&mcp.Tool{Name: tool, Description: "Internal observation for this Claude Mod's existing chat binding.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true},
		InputSchema: map[string]any{"type": "object", "properties": props, "additionalProperties": false,
			"required": []string{"adapter_key", "child_instance", "session_id", "revision", "asks_wake", "waiting_asks_wake"}},
	}, func(call context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		receiver, _ := call.Value(claudeBackgroundReceiverKey{}).(*messagesBackend)
		if receiver == nil || req.Params == nil {
			return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
		}
		input, ok := decodeClaudeBackgroundWatch(req.Params.Arguments)
		if !ok {
			return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
		}
		return claudeBackgroundReply(b.observeClaudeBackground(call, receiver, input))
	})
	gateway.ListHostTool(server, tool)
	server.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(call context.Context, method string, req mcp.Request) (mcp.Result, error) {
			params, ok := req.GetParams().(*mcp.CallToolParamsRaw)
			if method != "tools/call" || !ok || params == nil || params.Name != tool {
				return next(call, method, req)
			}
			input, ok := decodeClaudeBackgroundWatch(params.Arguments)
			if !ok {
				return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
			}
			owned, release, admitted := claim(call, input)
			if !admitted {
				return claudeBackgroundReply(claudeBackgroundOutcome(wire.OutcomeUnavailable))
			}
			defer release()
			return next(gateway.WithParkedHostTool(owned, modBackgroundWatchTool), method, req)
		}
	})
}

func (b *messagesBackend) observeClaudeBackground(call context.Context, receiver *messagesBackend, in claudeBackgroundWatchInput) gateway.MessagesWatchResult {
	return b.observeParked(call, receiver, parkedWatch{
		same: func(page wire.Page, meta gateway.WatchMetadata) bool {
			return page.Revision == in.Revision && meta.AsksWake == in.AsksWake && meta.WaitingAsksWake == in.WaitingAsksWake
		},
		finite: func() gateway.MessagesWatchResult {
			setup, cancel := context.WithTimeout(call, messagesWatchBudget)
			defer cancel()
			out, err := b.MessagesWatch(setup, gateway.MessagesWatchInput{Revision: in.Revision, WaitMs: headersLegacyWaitMs})
			if err != nil {
				return claudeBackgroundOutcome(wire.OutcomeUnavailable)
			}
			return out
		},
	})
}
