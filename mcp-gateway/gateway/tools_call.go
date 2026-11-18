package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ToolToolsCall calls any OpenAbstractions tool by name. It is always
// listed, so clients that read tools/list only once still reach the tools
// oa_tools_more reveals and the tools that are never listed.
const ToolToolsCall = "oa_tools_call"

const toolsCallDescription = "Call an OpenAbstractions tool by its name, with that tool's arguments. Use it for a tool that oa_tools_more described but that does not appear in your tool list."

const toolsMorePointer = "Call these tools directly, or through oa_tools_call when they do not appear in your tool list."

// ToolsCallInput names the inner tool and its arguments object.
type ToolsCallInput struct {
	Tool      string         `json:"tool" jsonschema:"the OpenAbstractions tool's name, such as oa_inference_job_status"`
	Arguments map[string]any `json:"arguments,omitempty" jsonschema:"the tool's arguments, as its input schema describes them"`
}

// addToolsCall lists oa_tools_call. unwrapToolsCall answers every call to it
// before it reaches this handler.
func addToolsCall(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: ToolToolsCall, Description: toolsCallDescription,
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: boolp(true), IdempotentHint: false, OpenWorldHint: boolp(true)}},
		func(context.Context, *mcp.CallToolRequest, ToolsCallInput) (*mcp.CallToolResult, any, error) {
			return nil, nil, errors.New("gateway: oa_tools_call reached no unwrapping")
		})
}

// shownToSession reports a tool the session's last tools/list answer held,
// or one DirectOnly keeps for direct calls. The host asks the person about
// each such tool by its own name, so oa_tools_call sends the model there.
func (d *disclosure) shownToSession(session mcp.Session, name string) bool {
	d.hostMu.Lock()
	direct := d.direct[name]
	d.hostMu.Unlock()
	if direct {
		return true
	}
	state := d.session(session)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.shown[name]
}

// DirectOnly keeps tools of s out of oa_tools_call: a host whose own
// relay records a tool's call by its name names it here, and the tool
// answers only a direct call.
func DirectOnly(s *mcp.Server, names ...string) {
	value, ok := disclosures.Load(s)
	if !ok {
		return
	}
	d := value.(*disclosure)
	d.hostMu.Lock()
	defer d.hostMu.Unlock()
	if d.direct == nil {
		d.direct = map[string]bool{}
	}
	for _, name := range names {
		if name != "" {
			d.direct[name] = true
		}
	}
}

// unwrapToolsCall turns a call to oa_tools_call into the inner tool's own
// call: every handler and middleware after it sees the inner name and
// arguments, exactly as for a direct call. It reaches only tools this
// session's last tool list did not show, and adds no authority.
func (d *disclosure) unwrapToolsCall(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
		call, ok := request.(*mcp.CallToolRequest)
		if method != "tools/call" || !ok || call.Params == nil || call.Params.Name != ToolToolsCall {
			return next(ctx, method, request)
		}
		var in struct {
			Tool      string          `json:"tool"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if len(call.Params.Arguments) != 0 {
			if err := json.Unmarshal(call.Params.Arguments, &in); err != nil {
				return toolsCallRefusal("oa_tools_call takes tool and an arguments object."), nil
			}
		}
		in.Tool = strings.TrimSpace(in.Tool)
		switch {
		case in.Tool == "":
			return toolsCallRefusal("oa_tools_call needs tool: an OpenAbstractions tool's name."), nil
		case in.Tool == ToolToolsCall:
			return toolsCallRefusal("oa_tools_call cannot call itself."), nil
		case d.shownToSession(call.Session, in.Tool):
			if !d.serverHolds(ctx, next, call.Session, in.Tool) {
				return toolsCallUnknown(ctx, next, call, in.Tool), nil
			}
			return toolsCallOutcome("listed", "Call "+in.Tool+" directly; it is in your tool list."), nil
		}
		if len(in.Arguments) == 0 || string(in.Arguments) == "null" {
			in.Arguments = json.RawMessage(`{}`)
		}
		params := *call.Params
		params.Name, params.Arguments = in.Tool, in.Arguments
		inner := *call
		inner.Params = &params
		result, err := next(ctx, method, &inner)
		if err != nil && strings.Contains(err.Error(), "unknown tool") {
			return toolsCallUnknown(ctx, next, call, in.Tool), nil
		}
		return result, err
	}
}

// serverHolds reports whether the server registers the tool name: a fresh
// tools/list through the chain records the server's whole list.
func (d *disclosure) serverHolds(ctx context.Context, next mcp.MethodHandler, session *mcp.ServerSession, name string) bool {
	if _, err := fullToolList(ctx, next, session); err != nil {
		return false
	}
	d.hostMu.Lock()
	defer d.hostMu.Unlock()
	return d.registered[name]
}

// toolsCallUnknown answers an unknown inner tool with oa_tools_more's
// groups, read through the same chain.
func toolsCallUnknown(ctx context.Context, next mcp.MethodHandler, call *mcp.CallToolRequest, tool string) *mcp.CallToolResult {
	message := "There is no OpenAbstractions tool " + tool + "."
	params := mcp.CallToolParamsRaw{Name: ToolToolsMore, Arguments: json.RawMessage(`{}`)}
	more := *call
	more.Params = &params
	if result, err := next(ctx, "tools/call", &more); err == nil {
		if listed, ok := result.(*mcp.CallToolResult); ok && !listed.IsError {
			var out ToolsMoreOutput
			if raw, err := json.Marshal(listed.StructuredContent); err == nil && json.Unmarshal(raw, &out) == nil && len(out.Groups) != 0 {
				names := make([]string, 0, len(out.Groups))
				for _, group := range out.Groups {
					names = append(names, group.Group)
				}
				message += " oa_tools_more describes the groups: " + strings.Join(names, ", ") + "."
			}
		}
	}
	return toolsCallRefusal(message)
}

func toolsCallRefusal(message string) *mcp.CallToolResult {
	return toolsCallOutcome("unknown_tool", message)
}

func toolsCallOutcome(outcome, message string) *mcp.CallToolResult {
	raw, _ := json.Marshal(map[string]string{"outcome": outcome, "message": message})
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: string(raw)}}}
}
