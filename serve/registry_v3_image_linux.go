//go:build linux

package main

import (
	"context"
	"errors"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// openRegistryProgramImage holds a provider program for registration. A
// Linux image has no signature; its standing is the root-only path
// openHeldApplicationImage checks on the held file.
func openRegistryProgramImage(ctx context.Context, peer fileid.Peer, program string) (*heldApplicationManifest, error) {
	return openHeldApplicationImage(ctx, peer, program)
}

func observeRegistryLegacyImage(ctx context.Context, program string) (key string, code identity.Code, proof identity.Proof, err error) {
	held, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return "", code, proof, err
	}
	defer func() { err = errors.Join(err, held.Close()) }()
	return held.key, held.Code, held.Proof, nil
}
