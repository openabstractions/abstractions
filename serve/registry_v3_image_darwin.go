//go:build darwin

package main

import (
	"context"
	"errors"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func openRegistryProgramImage(context.Context, fileid.Peer, string) (*oasetup.HeldApplicationManifest, error) {
	return nil, oasetup.ErrApplicationManifestUnsupported
}

func observeRegistryLegacyImage(ctx context.Context, program string) (key string, code identity.Code, proof identity.Proof, err error) {
	key, code, proof, _, err = observeRegistryImageStanding(ctx, program)
	return key, code, proof, err
}

// observeRegistryImageStanding holds the program file and reads its key,
// its code signature and ours (registryImageOurs) from the one handle.
func observeRegistryImageStanding(_ context.Context, program string) (key string, code identity.Code, proof identity.Proof, ours bool, err error) {
	f, err := os.Open(program)
	if err != nil {
		return "", code, proof, false, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if key, err = fileid.FileKeyOf(f); err != nil {
		return "", code, proof, false, err
	}
	code, proof, err = identity.VerifyHeldFile(f, nil)
	ours = err == nil && registryImageOurs(f, code, proof)
	return key, code, proof, ours, err
}
