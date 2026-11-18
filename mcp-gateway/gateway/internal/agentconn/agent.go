package agentconn

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// Agent is the per-agent behaviour of one agent connection. The shared
// connection code calls it and never names an agent; a nil Agent is a plain
// app connection.
type Agent interface {
	// Serve runs the MCP connection for this agent's host program.
	Serve(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error
	// HostTools reports whether the agent limits a woken turn's host tools
	// itself and reports the peer's full-tools mark on body reads.
	HostTools() bool
	// PersonTurn reports whether a person's turn that ended a woken turn
	// chain is told to the runtime.
	PersonTurn() bool
	// Presence reports whether the agent announces its receiving interfaces
	// and renews them when its routing changes.
	Presence() bool
	// Relay reports whether the handover relay binds the successor from each
	// call's thread metadata.
	Relay() bool
	// ChatTools adds the chat lifecycle tools a plug of this agent serves
	// in place of oa_chat_start and oa_chat_end, or is nil for those.
	ChatTools() func(context.Context, *mcp.Server, *hostChatBinding) error
}

// agentValue is one agent's Agent: its connection server and its facts.
type agentValue struct {
	serve                                  func(context.Context, *mcp.Server, *messagesBackend, agentServe) error
	hostTools, personTurn, presence, relay bool
	chatTools                              func(context.Context, *mcp.Server, *hostChatBinding) error
}

func (a agentValue) Serve(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
	return a.serve(ctx, server, b, c)
}
func (a agentValue) HostTools() bool { return a.hostTools }
func (a agentValue) ChatTools() func(context.Context, *mcp.Server, *hostChatBinding) error {
	return a.chatTools
}
func (a agentValue) PersonTurn() bool { return a.personTurn }
func (a agentValue) Presence() bool   { return a.presence }
func (a agentValue) Relay() bool      { return a.relay }

// overTransport serves a connection with a server that needs only the MCP
// transport.
func overTransport(serve func(context.Context, *mcp.Server, *messagesBackend, mcp.Transport) error) func(context.Context, *mcp.Server, *messagesBackend, agentServe) error {
	return func(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
		return serve(ctx, server, b, c.transport)
	}
}

// agentFor returns the Agent of an application name, or nil for a plain app.
func agentFor(application string) Agent {
	if h := hosted.Load(); h != nil && h.application == application {
		return h.agent
	}
	if agent, ok := agentsByBase[nativecli.AgentApplicationBase(application)]; ok {
		return agent
	}
	return nil
}
