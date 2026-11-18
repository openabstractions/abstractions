//go:build darwin || linux

package setup

import (
	"context"
	"errors"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// deleteAgentImagePinned removes the name program while it names the pinned
// single-link regular file. A link at program is refused and kept.
func deleteAgentImagePinned(ctx context.Context, program string, pinned fileid.FileID) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	id, err := fileid.Resolve(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return err
	}
	if !id.Equal(pinned) || id.Links() != 1 || id.IsDir() {
		return AgentStop(ErrAgentStopChanged, errors.New("staged connection changed; preserved"))
	}
	return os.Remove(program)
}
