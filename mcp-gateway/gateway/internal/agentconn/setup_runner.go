package agentconn

import (
	"context"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/setupio"
)

type cliResult = setupio.CLIResult
type setupRunner func(context.Context, string, string, []string) (cliResult, error)
