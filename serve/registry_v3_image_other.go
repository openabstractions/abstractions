//go:build !windows && !linux && !darwin

package main

import (
	"context"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func openRegistryProgramImage(context.Context, fileid.Peer, string) (*oasetup.HeldApplicationManifest, error) {
	return nil, oasetup.ErrApplicationManifestUnsupported
}

func observeRegistryLegacyImage(ctx context.Context, program string) (string, identity.Code, identity.Proof, error) {
	key, err := fileid.FileKey(program)
	if err != nil {
		return "", identity.Code{}, 0, err
	}
	code, proof, err := identity.VerifyFile(program, nil)
	return key, code, proof, err
}

// observeRegistryImageStanding is observeRegistryLegacyImage; only a Windows
// image carries the running OpenAbstractions' signer, so ours is false.
func observeRegistryImageStanding(ctx context.Context, program string) (string, identity.Code, identity.Proof, bool, error) {
	key, code, proof, err := observeRegistryLegacyImage(ctx, program)
	return key, code, proof, false, err
}
