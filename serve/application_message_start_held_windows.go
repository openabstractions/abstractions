package main

import (
	"context"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// openMessageStartHeld is the trusted image hold.
func openMessageStartHeld(ctx context.Context, program string) (*heldApplicationManifest, error) {
	return openTrustedApplicationImage(ctx, fileid.Self, program)
}
