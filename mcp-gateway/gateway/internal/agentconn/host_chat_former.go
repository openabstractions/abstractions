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
)

// HostChatAdapterKeyAtStart is a HostChat whose program handed the helper,
// at start, the key its host pieces send as adapter_key.
type HostChatAdapterKeyAtStart interface {
	AdapterKeyAtStart() string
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

// addFormerChatStart serves the host's earlier start tool under each
// former-names form filled with the plug's own declaration name. A catalogue
// helper base gives its entry's name instead (oa-<name>-integration gives
// <name>). A name outside the registry's name grammar, or a tool name the
// server already lists or that lies among oa_chat_* and oa_messages_*, is
// left out with one log line. A call runs start, the handler of
// oa_chat_start, on the translated arguments.
func addFormerChatStart(server *mcp.Server, chat *hostChatBinding, start mcp.ToolHandler) {
	formerHost, ok := chat.host.(HostChatFormerStart)
	if !ok {
		return
	}
	former, ok := formerHost.FormerChatStart()
	if !ok {
		return
	}
	name := chat.b.app()
	if entry := integrations.NameOf(name); entry != "" {
		name = entry
	}
	if !manifest.ValidName(name) {
		log.Printf("agent plug: the declaration name %q is outside the registry's name grammar; no former start tool is served", name)
		return
	}
	listed, err := serverToolNames(chat.lifetime, server)
	if err != nil {
		log.Printf("agent plug: the plug's tools could not be listed, so no former start tool is served: %v", err)
		return
	}
	for _, tool := range gateway.MessagesBoxFormerToolNames(name) {
		switch {
		case strings.HasPrefix(tool, "oa_chat_") || strings.HasPrefix(tool, "oa_messages_"):
			log.Printf("agent plug: the former start name %s lies among oa_chat_* and oa_messages_*; it is not served", tool)
			continue
		case listed[tool]:
			log.Printf("agent plug: the former start name %s is a tool the plug already lists; it is not served", tool)
			continue
		}
		server.AddTool(&mcp.Tool{Name: tool, Description: "The earlier name of oa_chat_start, kept for host pieces of an earlier release.", InputSchema: former.Schema},
			func(call context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				raw := json.RawMessage(`{}`)
				if request.Params != nil && len(request.Params.Arguments) != 0 {
					raw = request.Params.Arguments
				}
				translated, err := former.Arguments(raw)
				if err != nil {
					return formerAnswer(former, `{"outcome":"invalid"}`, true), nil
				}
				next := *request
				params := *request.Params
				params.Arguments = translated
				next.Params = &params
				result, err := start(call, &next)
				if err != nil || result == nil || len(result.Content) == 0 {
					return result, err
				}
				text, ok := result.Content[0].(*mcp.TextContent)
				if !ok {
					return result, nil
				}
				return formerAnswer(former, text.Text, result.IsError), nil
			})
	}
}

// formerAnswer is oa_chat_start's answer in the earlier shape, its error
// flag the generic one.
func formerAnswer(former FormerChatStart, generic string, failed bool) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: string(former.Answer(json.RawMessage(generic)))}}}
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
