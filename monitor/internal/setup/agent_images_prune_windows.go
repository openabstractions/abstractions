package setup

import (
	"context"
	"os"
	"path/filepath"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// PruneMovedAgentImages deletes the helper copies an update moved aside in
// root. A copy a running app still holds open refuses deletion and stays for
// a later pass. It returns how many copies it removed and how many it kept.
func PruneMovedAgentImages(ctx context.Context, root string) (removed, kept int) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, 0
	}
	for _, entry := range entries {
		if ctx.Err() != nil {
			return removed, kept
		}
		path := filepath.Join(root, entry.Name())
		if _, moved := nativecli.MovedAgentImage(path); !moved || !entry.Type().IsRegular() {
			continue
		}
		id, err := fileid.Resolve(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
		if err == nil {
			err = deleteAgentImagePinned(ctx, path, id)
		}
		if err != nil {
			kept++
			continue
		}
		removed++
	}
	return removed, kept
}

// PruneInstalledMovedAgentImages runs PruneMovedAgentImages on the installed
// runtime's helper folder.
func PruneInstalledMovedAgentImages(ctx context.Context) (removed, kept int) {
	home, err := CurrentHome()
	if err != nil || home.Isolated {
		return 0, 0
	}
	return PruneMovedAgentImages(ctx, filepath.Join(home.Config, "agent-integrations"))
}
