package agentconn

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// movedImageRoute serves one tool call: local runs it on this process's own
// server. Once Setup has moved this connector's image aside for an update,
// the runtime names this process by the moved file and refuses it, so a
// dedicated helper passes the call to its successor (agent_handover.go).
// The move is read per call because it happens while the connector runs.
type movedImageRoute func(ctx context.Context, request mcp.Request, local func(context.Context) (mcp.Result, error)) (mcp.Result, error)

// movedImageMiddleware sends every tool call through route and passes other
// methods to this process's server.
func movedImageMiddleware(route movedImageRoute) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, request)
			}
			return route(ctx, request, func(ctx context.Context) (mcp.Result, error) { return next(ctx, method, request) })
		}
	}
}

// movedImageAnswer is a tool error answering a call with sentence.
func movedImageAnswer(sentence string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: sentence}}}
}
