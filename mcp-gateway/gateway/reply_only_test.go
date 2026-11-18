package gateway

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type openGate struct{}

func (openGate) ReplyOnlyRefusal(context.Context, string, json.RawMessage) string { return "" }

func TestReplyOnlyRefusesACallWhoseParametersItCannotRead(t *testing.T) {
	reached := false
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		reached = true
		return &mcp.CallToolResult{}, nil
	}
	handler := replyOnlyMiddleware(openGate{})(next)
	request := &mcp.ServerRequest[*mcp.CallToolParams]{Params: &mcp.CallToolParams{Name: "oa_tools_call"}}
	result, err := handler(t.Context(), "tools/call", request)
	if err != nil {
		t.Fatal(err)
	}
	if reached {
		t.Fatal("a tool call with unreadable parameters reached the backend")
	}
	if call, ok := result.(*mcp.CallToolResult); !ok || !call.IsError {
		t.Fatalf("result = %#v, want a refusal", result)
	}
}
