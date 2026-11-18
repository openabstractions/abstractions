//go:build windows

package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// Capture the identity, signer and pin from the same no-write held image.
// Unchanged file keys alone cannot detect an in-place replacement.
func openOwnRegistrationImage(ctx context.Context, peer fileid.Peer, program string) (_ *oasetup.HeldApplicationManifest, err error) {
	held, err := oasetup.OpenHeldApplicationImage(ctx, peer, program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, held.Close())
		}
	}()
	held.Code, held.Proof, err = identity.VerifyHeldFile(held.File, nil)
	if err != nil {
		return nil, err
	}
	if oasetup.HeldSigned(held) {
		size := int64(uint64(held.Stamp.FileSizeHigh)<<32 | uint64(held.Stamp.FileSizeLow))
		held.Bytes, err = oasetup.ReadApplicationManifestResource(held.File, size)
		if err != nil {
			return nil, err
		}
		held.Panel, err = oasetup.ReadApplicationPanelResource(held.File, size)
	} else {
		held.ImageSHA256, held.ImageSize, err = oasetup.ApplicationHeldPin(ctx, held)
	}
	if err != nil {
		return nil, err
	}
	if err = held.Recheck(ctx); err != nil {
		return nil, err
	}
	return held, nil
}
