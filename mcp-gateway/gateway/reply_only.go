package gateway

import (
	"context"
	"encoding/json"
	"log"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ReplyOnlyGate is a backend that marks turns another agent's message
// started (S5 ruling, 2026-11-22). It returns the refusal for a tool call
// such a turn may not make, or "".
type ReplyOnlyGate interface {
	ReplyOnlyRefusal(ctx context.Context, name string, arguments json.RawMessage) string
}

// replyOnlyUnreadable is the refusal for a tool call whose parameters the
// reply-only check cannot read.
const replyOnlyUnreadable = "OpenAbstractions could not check this tool call, so it did not run it."

// replyOnlyMiddleware refuses a tool call the gate refuses, with the gate's
// reason as the tool's error text, and refuses a call whose parameters it
// cannot read. Nothing reaches the backend.
func replyOnlyMiddleware(gate ReplyOnlyGate) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method != "tools/call" {
				return next(ctx, method, request)
			}
			params, ok := request.GetParams().(*mcp.CallToolParamsRaw)
			if !ok {
				log.Printf("gateway: tool call refused: its parameters arrived as %T, which the reply-only check cannot read", request.GetParams())
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: replyOnlyUnreadable}}}, nil
			}
			if reason := gate.ReplyOnlyRefusal(ctx, params.Name, params.Arguments); reason != "" {
				return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: reason}}}, nil
			}
			return next(ctx, method, request)
		}
	}
}
