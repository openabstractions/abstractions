//go:build !windows && !linux

package agentconn

import (
	"context"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/handover"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// routeMovedImageCall serves every call locally on macOS: an update
// publishes a new helper path and leaves the running image's name alone.
func routeMovedImageCall(ctx context.Context, _ mcp.Request, local func(context.Context) (mcp.Result, error)) (mcp.Result, error) {
	return local(ctx)
}

// ownImageMoved is false on macOS for the same reason.
func ownImageMoved() bool { return false }

func ownImagePath() string { return "" }

func ownImageKey(context.Context) (string, error) { return "", nil }

// agentSuccessorLauncher is nil on macOS: a running helper keeps its
// admitted image there, so no handover is needed.
func agentSuccessorLauncher(string, string, []string, []string) func(context.Context) (*handover.Successor, error) {
	return nil
}

// plugSuccessorLauncher is nil on macOS for the same reason.
func plugSuccessorLauncher(string, string, []string, []string) func(context.Context) (*handover.Successor, error) {
	return nil
}
