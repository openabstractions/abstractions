package cacheproducer

import (
	"context"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/setupio"
)

func RunClaude(ctx context.Context, program, directory string, args []string) ([]byte, error) {
	return setupio.RunClaude(ctx, program, directory, args)
}
