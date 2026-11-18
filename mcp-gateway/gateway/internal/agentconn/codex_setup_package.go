package agentconn

import (
	"context"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/setupio"
)

func setupCodexCLIIdentity(ctx context.Context, program string) (setupIdentityRef, string, error) {
	return setupio.CodexCLIIdentity(ctx, program)
}
