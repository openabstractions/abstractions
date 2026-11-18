package agentconn

import (
	"context"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// claudeCurrentHelper reports a helper running from its own unmoved image,
// the condition for the Mod's parked background watch. A signature is not
// required: the parked watch reads the same chat inbox as the ordinary
// watch, and an unsigned preview that renewed every 25 s wrote 144 rows an
// idle hour into Claude's resumed ledger (2026-12-05).
func claudeCurrentHelper(ctx context.Context, program string) bool {
	held, err := nativecli.OpenMovableSource(ctx, program)
	if err != nil {
		return false
	}
	defer held.Close()
	kept, err := fileid.FileKeyOf(held)
	if err != nil {
		return false
	}
	running, err := agentChildImageKey(ctx, os.Getpid())
	return err == nil && running == kept && !ownImageMoved()
}
