//go:build !windows

package main

import (
	"context"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// macOS owns application evidence through its sealed native bundle.
func openOwnRegistrationImage(ctx context.Context, peer fileid.Peer, program string) (*heldApplicationManifest, error) {
	return openSignedApplicationManifest(ctx, peer, program)
}
