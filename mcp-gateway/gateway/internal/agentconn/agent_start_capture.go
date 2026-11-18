package agentconn

import (
	"context"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/internal/wake"
)

// The exit capture of a woken turn lives in gateway/wake.
type (
	agentStartExecution    = wake.Execution
	agentStartExitMetadata = wake.ExitMetadata
)

var agentStartMetadata = wake.Exit

const agentStartCaptureBudget = wake.CaptureBudget

// submitAgentStartMetadata writes the exit record to this machine's runtime.
func submitAgentStartMetadata(ctx context.Context, metadata agentStartExitMetadata) (string, error) {
	call, cancel := context.WithTimeout(ctx, agentStartCaptureBudget)
	defer cancel()
	return wake.Submit(call, receiverStartMachine(), metadata)
}
