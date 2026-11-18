//go:build !windows

package agentconn

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/startprofile"
)

func selectAgentStartCLI(context.Context, startprofile.Profile, func(context.Context, string) ([]byte, error)) (agentStartCLI, error) {
	return nil, errors.New("native_product_selection_unsupported")
}
