package plug

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/internal/plugruntime"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/layout"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// Run serves one plug process until ctx ends or the process that started it
// closes its standard input. Started by your program, it is one chat's MCP
// server. Started by OpenAbstractions with InstanceArgument, it answers
// OpenAbstractions' requests to wake a chat and to update or remove the
// connection. panel is your Panel manifest: how OpenAbstractions shows your
// plug, the versions of your program you tested, and whether a woken turn
// also limits your program's own tools. A nil Host serves OpenAbstractions'
// tools to any MCP client; its chats are never woken.
func Run(ctx context.Context, host Host, panel registration.PanelManifest) error {
	declareAgent(panel.AgentHost)
	state, err := stateFolder()
	if err != nil {
		return err
	}
	if host == nil {
		return serveTools(ctx, state)
	}
	if instanceMode() {
		return serveInstance(ctx, host, panel.Name, panelWakePolicy(panel), state)
	}
	return serveChat(ctx, host, panel, state)
}

// stateFolder is the folder the gateway library keeps its records in for
// the person signed in to this computer.
func stateFolder() (string, error) {
	return layout.GatewayState()
}

// serveTools serves OpenAbstractions' tools over standard input and output
// with no mailbox.
func serveTools(ctx context.Context, state string) error {
	backend, err := gateway.NewOA(plugruntime.Machine(), state)
	if err != nil {
		return err
	}
	server := gateway.NewServer(backend)
	gateway.GuardServer(server, nil)
	err = server.Run(ctx, &mcp.StdioTransport{})
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return nil
	}
	return err
}
