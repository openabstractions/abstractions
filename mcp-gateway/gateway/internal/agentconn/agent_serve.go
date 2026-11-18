package agentconn

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/chatlifetime"
)

// chatReceivingPresence reports whether the connection's admission still lets
// its chat receive: open, not final, within its lease and ready.
func chatReceivingPresence(ctx context.Context, b *messagesBackend) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.status == nil || b.status.admission == nil {
		return errReceivingUnavailable
	}
	state := b.status.admission.Snapshot()
	if state.Closed || state.Final || !state.Within(time.Now()) {
		return errReceivingUnavailable
	}
	if !state.Ready {
		return errReceivingSuspended
	}
	return nil
}

// receivingRetired reports a connection whose admission is closed or final.
func receivingRetired(b *messagesBackend) bool {
	if b.status == nil || b.status.admission == nil {
		return true
	}
	state := b.status.admission.Snapshot()
	return state.Closed || state.Final
}

// Run returns only after the listener is cancelled and joined. Its caller's
// admitted-agent owner then withdraws the original native inbox association.
func runNativeMCPServer(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string) error {
	return runNativeMCPServerTransport(ctx, server, backend, directory, guardedStdioTransport())
}

// guardAgentServer makes a handler panic a typed error. It is added last, so it
// is the outermost middleware.
func guardAgentServer(server *mcp.Server) {
	gateway.GuardServer(server, func(method string, recovered any, stack []byte) {
		//unchecked: diagnostic on a recovered fault; stderr has no fallback destination
		fmt.Fprintf(os.Stderr, "openabstractions-mcp pid=%d: recovered panic in %s: %v\n%s", os.Getpid(), method, recovered, stack)
	})
}

// The pause before a stopped receiver starts again grows from one second to
// thirty. receiverPauseDivisor is 1 in production; the chaos tests
// shorten every receiver pause with it.
var receiverPauseDivisor = time.Duration(1)

func runNativeMCPServerTransport(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string, transport mcp.Transport) error {
	return chatlifetime.Run(ctx, func(ctx context.Context) error {
		return serveNativeMCPConnection(ctx, server, backend, directory, transport)
	})
}

// agentServe is the connection an Agent serves: the state folder and the MCP
// transport.
type agentServe struct {
	directory string
	transport mcp.Transport
}

// serveNativeMCPConnection serves one MCP connection: through the connection's
// agent when the backend has one, and as a plain app connection otherwise.
func serveNativeMCPConnection(ctx context.Context, server *mcp.Server, backend gateway.Backend, directory string, transport mcp.Transport) error {
	if b, ok := backend.(*messagesBackend); ok {
		if agent := agentFor(b.app()); agent != nil {
			return agent.Serve(ctx, server, b, agentServe{directory: directory, transport: transport})
		}
	}
	guardAgentServer(server)
	return server.Run(ctx, transport)
}

var errReceivingUnavailable = errors.New("native receiving unavailable")
