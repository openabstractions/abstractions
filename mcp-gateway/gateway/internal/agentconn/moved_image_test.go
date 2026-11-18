package agentconn

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Tool calls go through the moved-image route with their own context, and
// other methods pass to the server.
func TestMovedImageMiddlewareRoutesToolCalls(t *testing.T) {
	ctx := testCaller(t)
	reached := 0
	next := func(context.Context, string, mcp.Request) (mcp.Result, error) {
		reached++
		return &mcp.CallToolResult{}, nil
	}
	answer := movedImageAnswer("moved")
	moved := movedImageMiddleware(func(received context.Context, _ mcp.Request, _ func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
		if received != ctx {
			t.Fatal("the moved-image route did not receive the tool caller context")
		}
		return answer, nil
	})(next)
	if result, err := moved(ctx, "tools/call", nil); err != nil || result != answer || reached != 0 {
		t.Fatalf("moved connector call: %+v %v reached=%d", result, err, reached)
	}
	if _, err := moved(context.Background(), "tools/list", nil); err != nil || reached != 1 {
		t.Fatal("tools/list did not pass through", err)
	}
	current := movedImageMiddleware(routeMovedImageCall)(next)
	if result, err := current(context.Background(), "tools/call", nil); err != nil || result.(*mcp.CallToolResult).IsError || reached != 2 {
		t.Fatal("current connector call was answered", result, err)
	}
}
