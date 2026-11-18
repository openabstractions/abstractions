package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// openMessageStartHeld is the trusted image hold.
func openMessageStartHeld(ctx context.Context, program string) (*oasetup.HeldApplicationManifest, error) {
	return openTrustedApplicationImage(ctx, fileid.Self, program)
}
