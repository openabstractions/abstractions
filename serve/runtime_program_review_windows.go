//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

func captureProgramReviewImage(ctx context.Context, program string) (*oasetup.HeldApplicationManifest, string, error) {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, "", err
	}
	if applicationV3HeldKey(held) == "" || identity.NormalizeSubjectProgram(applicationV3HeldProgram(held)) != program {
		held.Close()
		return nil, "", errors.New("program review: image identity unavailable")
	}
	if _, err := registryHeldImageToolsRelative(ctx, held); err != nil {
		held.Close()
		return nil, "", err
	}
	digest, err := oasetup.RegistryHeldImageSHA256(ctx, held)
	if err != nil {
		held.Close()
		return nil, "", err
	}
	// Existing native signature observation supplies no authority on failure.
	// A contained, held mismatch may still offer Repair while Keep stays absent.
	if code, proof, verifyErr := identity.VerifyHeldFile(held.File, nil); verifyErr == nil {
		held.Code, held.Proof = code, proof
	}
	if err := held.Recheck(ctx); err != nil {
		held.Close()
		return nil, "", err
	}
	return held, digest, nil
}
