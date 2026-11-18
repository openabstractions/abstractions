package agentconn

import (
	"context"
	"encoding/json"
	"log"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/openabstractions/abstraction-facade/go/manifest"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// HostChatAdapterKeyAtStart is a HostChat whose program handed the helper,
// at start, the key its host pieces send as adapter_key.
type HostChatAdapterKeyAtStart interface {
	AdapterKeyAtStart() string
}

// HostChatHandsKeyAtStart is a HostChat that says whether its program hands
// the helper its key at start. A HostChat without it hands one when it is a
// HostChatAdapterKeyAtStart.
type HostChatHandsKeyAtStart interface {
	HandsAdapterKeyAtStart() bool
}

// handsKeyAtStart reports whether host's program hands the helper its key at
// start.
func handsKeyAtStart(host HostChat) bool {
	if hands, ok := host.(HostChatHandsKeyAtStart); ok {
		return hands.HandsAdapterKeyAtStart()
	}
	_, ok := host.(HostChatAdapterKeyAtStart)
	return ok
}

// FormerChatStart translates an earlier start tool to oa_chat_start.
type FormerChatStart struct {
	Schema    map[string]any
	Arguments func(json.RawMessage) (json.RawMessage, error)
	Answer    func(json.RawMessage) json.RawMessage
}

// HostChatFormerStart is a HostChat whose earlier host pieces still call a
// start tool under a former-names form.
type HostChatFormerStart interface {
	FormerChatStart() (FormerChatStart, bool)
}

// FormerChatEnd translates an earlier end tool to oa_chat_end.
type FormerChatEnd struct {
	Schema    map[string]any
	Arguments func(json.RawMessage) (json.RawMessage, error)
	Answer    func(json.RawMessage) json.RawMessage
}

// HostChatFormerEnd is a HostChat whose earlier host pieces still call an
// end tool under a former-names form.
type HostChatFormerEnd interface {
	FormerChatEnd() (FormerChatEnd, bool)
}

// formerChatEndOf is host's translation of its earlier end tool, if any.
func formerChatEndOf(host HostChat) (FormerChatEnd, bool) {
	former, ok := host.(HostChatFormerEnd)
	if !ok {
		return FormerChatEnd{}, false
	}
	return former.FormerChatEnd()
}

// latchAdapterAtStart latches the key the host handed the helper at start,
// before the first request. A malformed key latches nothing.
func (h *hostChatBinding) latchAdapterAtStart() {
	start, ok := h.host.(HostChatAdapterKeyAtStart)
	if !ok {
		return
	}
	key := start.AdapterKeyAtStart()
	if key == "" {
		return
	}
	if !messagesAdapterKeyPattern.MatchString(key) {
		log.Print("agent plug: the adapter key named at start is malformed; none is latched")
		return
	}
	h.presentAdapter(key)
}

// plugFormerName is the name a plug's former-names forms are filled with:
// the declaration name, then the name it is served as, then that name's
// catalogue entry (oa-<name>-integration gives <name>). ok is false for a
// name outside the registry's name grammar.
func plugFormerName(application string) (string, bool) {
	if as, ok := agentServedAs[nativecli.AgentApplicationBase(application)]; ok {
		application = as
	}
	if entry := integrations.NameOf(application); entry != "" {
		application = entry
	}
	return application, manifest.ValidName(application)
}

// formerCall marks a call that reached a generic lifecycle handler through
// a former name.
type formerCall struct{}

func isFormerCall(ctx context.Context) bool {
	return ctx.Value(formerCall{}) != nil
}

// formerToolNames are the former names of generic the plug serves on
// server: each former-names form of generic filled with plugFormerName,
// leaving out, with one log line, a name among oa_chat_* and oa_messages_*
// or one the server already lists.
func formerToolNames(chat *hostChatBinding, server *mcp.Server, generic string) []string {
	name, ok := plugFormerName(chat.b.app())
	if !ok {
		log.Printf("agent plug: the declaration name %q is outside the registry's name grammar; no former name of %s is served", name, generic)
		return nil
	}
	listed, err := serverToolNames(chat.lifetime, server)
	if err != nil {
		log.Printf("agent plug: the plug's tools could not be listed, so no former name of %s is served: %v", generic, err)
		return nil
	}
	kind := "start"
	if generic == ToolChatEnd {
		kind = "end"
	}
	var tools []string
	for _, tool := range gateway.MessagesPlugFormerToolNames(name, generic) {
		switch {
		case strings.HasPrefix(tool, "oa_chat_") || strings.HasPrefix(tool, "oa_messages_"):
			log.Printf("agent plug: the former %s name %s lies among oa_chat_* and oa_messages_*; it is not served", kind, tool)
			continue
		case listed[tool]:
			log.Printf("agent plug: the former %s name %s is a tool the plug already lists; it is not served", kind, tool)
			continue
		}
		tools = append(tools, tool)
	}
	return tools
}

// addFormerChatStart serves the host's earlier start tool under each former
// name of oa_chat_start. A call runs start, the handler of oa_chat_start, on
// the translated arguments.
func addFormerChatStart(server *mcp.Server, chat *hostChatBinding, start mcp.ToolHandler) {
	formerHost, ok := chat.host.(HostChatFormerStart)
	if !ok {
		return
	}
	former, ok := formerHost.FormerChatStart()
	if !ok {
		return
	}
	for _, tool := range formerToolNames(chat, server, ToolChatStart) {
		server.AddTool(&mcp.Tool{Name: tool, Description: "The earlier name of oa_chat_start, kept for host pieces of an earlier release.", InputSchema: former.Schema},
			formerHandler(former.Arguments, former.Answer, start))
	}
}

// addFormerChatEnd serves the host's earlier end tool under each former
// name of oa_chat_end. A call runs end, the handler of oa_chat_end, on the
// translated arguments, with its adapter-key check unchanged.
func addFormerChatEnd(server *mcp.Server, chat *hostChatBinding, end mcp.ToolHandler) {
	former, ok := formerChatEndOf(chat.host)
	if !ok {
		return
	}
	for _, tool := range formerToolNames(chat, server, ToolChatEnd) {
		server.AddTool(&mcp.Tool{Name: tool, Description: "The earlier name of oa_chat_end, kept for host pieces of an earlier release.", InputSchema: former.Schema},
			formerHandler(former.Arguments, former.Answer, end))
	}
}

// formerHandler runs generic on the arguments translate gives and answers
// in the earlier shape answer gives, the error flag the generic one. An
// argument translate refuses answers invalid.
func formerHandler(translate func(json.RawMessage) (json.RawMessage, error), answer func(json.RawMessage) json.RawMessage, generic mcp.ToolHandler) mcp.ToolHandler {
	return func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		raw := json.RawMessage(`{}`)
		if request.Params != nil && len(request.Params.Arguments) != 0 {
			raw = request.Params.Arguments
		}
		translated, err := translate(raw)
		if err != nil {
			return formerAnswer(answer, `{"outcome":"invalid"}`, true), nil
		}
		next := *request
		params := mcp.CallToolParamsRaw{}
		if request.Params != nil {
			params = *request.Params
		}
		params.Arguments = translated
		next.Params = &params
		result, err := generic(context.WithValue(call, formerCall{}, true), &next)
		if err != nil || result == nil || len(result.Content) == 0 {
			return result, err
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			return result, nil
		}
		return formerAnswer(answer, text.Text, result.IsError), nil
	}
}

// formerAnswer is a generic answer in the earlier shape, its error flag the
// generic one.
func formerAnswer(answer func(json.RawMessage) json.RawMessage, generic string, failed bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(answer(json.RawMessage(generic)))}}}
}

// serverToolNames lists the tools server lists to a new session, read
// through an in-memory session of its own with no tool call. The groups a
// session discloses through oa_tools_more are left out: their tools are the
// gateway's own, and none has the oa_<name>_session_start form
// (TestHiddenToolGroupsHoldNoFormerStartName holds that).
func serverToolNames(ctx context.Context, server *mcp.Server) (map[string]bool, error) {
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	served, err := server.Connect(ctx, serverEnd, nil)
	if err != nil {
		return nil, err
	}
	defer served.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "former-start-list", Version: "1"}, nil)
	session, err := client.Connect(ctx, clientEnd, nil)
	if err != nil {
		return nil, err
	}
	defer session.Close()
	names := map[string]bool{}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			return nil, err
		}
		names[tool.Name] = true
	}
	return names, nil
}
