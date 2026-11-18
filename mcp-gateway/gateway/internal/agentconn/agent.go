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
	// PersonTurn reports whether a person's turn that ended a woken turn
	// chain is told to the runtime.
	PersonTurn() bool
	// Presence reports whether the agent announces its receiving interfaces
	// and renews them when its routing changes.
	Presence() bool
	// ResultLimit is the host program's limit on one tool result in
	// tokens, from the program's own setting; 0 states none.
	ResultLimit() int
}

// agentValue is one agent's Agent: its connection server and its facts.
type agentValue struct {
	serve                func(context.Context, *mcp.Server, *messagesBackend, agentServe) error
	personTurn, presence bool
	resultLimit          int
	// statesTurnStart: the host states how each chat turn started.
	statesTurnStart bool
}

func (a agentValue) Serve(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
	return a.serve(ctx, server, b, c)
}
func (a agentValue) PersonTurn() bool { return a.personTurn }
func (a agentValue) Presence() bool   { return a.presence }
func (a agentValue) ResultLimit() int { return a.resultLimit }

// AnswersActionApprovals reports whether this connection's app may answer
// other apps' action approvals: its host states how each chat turn started,
// and its chats list the two approval tools.
func (b *messagesBackend) AnswersActionApprovals() bool {
	a, ok := agentFor(b.app()).(agentValue)
	return ok && a.statesTurnStart
}

// overTransport serves a connection with a server that needs only the MCP
// transport.
func overTransport(serve func(context.Context, *mcp.Server, *messagesBackend, mcp.Transport) error) func(context.Context, *mcp.Server, *messagesBackend, agentServe) error {
	return func(ctx context.Context, server *mcp.Server, b *messagesBackend, c agentServe) error {
		return serve(ctx, server, b, c.transport)
	}
}

// ServeAgentAs makes application serve as the application named as: a test
// runs a plug under another name, its former tool names are filled with
// as's name, and its successor receives the same binding calls. Only
// plugtest calls it.
func ServeAgentAs(application, as string) {
	agentServedAs[nativecli.AgentApplicationBase(application)] = nativecli.AgentApplicationBase(as)
}

// agentServedAs maps an application's base to the base whose agent it
// serves as.
var agentServedAs = map[string]string{}

// agentFor returns the Agent of an application name, or nil for a plain app.
func agentFor(application string) Agent {
	if h := hosted.Load(); h != nil && h.application == application {
		return h.agent
	}
	return nil
}
