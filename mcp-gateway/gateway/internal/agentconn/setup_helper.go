package agentconn

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/connector/setupio"
)

// starterContext is the context of a command run from a command line. The
// command has no clock of its own: it runs until its starter ends it, by an
// interrupt or by stopping its process tree.
func starterContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

type setupIdentityRef = setupio.IdentityRef

func setupIdentity(ctx context.Context, path string, directory bool) (fileid.Handle, string, error) {
	return setupio.Open(ctx, path, directory)
}

func setupIdentitiesCurrent(ctx context.Context, handles []setupIdentityRef) bool {
	return setupio.Current(ctx, handles)
}
