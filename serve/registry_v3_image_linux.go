//go:build linux

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// openRegistryProgramImage holds a provider program for registration. A
// Linux image has no signature; its standing is the root-only path
// openHeldApplicationImage checks on the held file.
func openRegistryProgramImage(ctx context.Context, peer fileid.Peer, program string) (*oasetup.HeldApplicationManifest, error) {
	return oasetup.OpenHeldApplicationImage(ctx, peer, program)
}

func observeRegistryLegacyImage(ctx context.Context, program string) (key string, code identity.Code, proof identity.Proof, err error) {
	key, code, proof, _, err = observeRegistryImageStanding(ctx, program)
	return key, code, proof, err
}

// registryImageOurs is a held Linux image's own standing: its detached
// signature, verified over the held file's bytes, carries the running
// OpenAbstractions' signer (standingSameSignerHeld). This is the rule
// standingPackageImage applies to a package program outside the protected
// engines folder. A test replaces it.
var registryImageOurs = func(held *oasetup.HeldApplicationManifest) bool {
	return held.Signed && standingSameSignerHeld(held.File)
}

// observeRegistryImageStanding is observeRegistryLegacyImage that also
// reports ours for the same held file the key comes from.
func observeRegistryImageStanding(ctx context.Context, program string) (key string, code identity.Code, proof identity.Proof, ours bool, err error) {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return "", code, proof, false, err
	}
	defer func() { err = errors.Join(err, held.Close()) }()
	return held.Key, held.Code, held.Proof, registryImageOurs(held), nil
}
