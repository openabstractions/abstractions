//go:build windows

package main

import (
	"context"
	"errors"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// Capture the identity, signer and pin from the same no-write held image.
// Unchanged file keys alone cannot detect an in-place replacement.
func openOwnRegistrationImage(ctx context.Context, peer fileid.Peer, program string) (_ *heldApplicationManifest, err error) {
	held, err := openHeldApplicationImage(ctx, peer, program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, held.Close())
		}
	}()
	held.Code, held.Proof, err = identity.VerifyHeldFile(held.file, nil)
	if err != nil {
		return nil, err
	}
	if heldSigned(held) {
		size := int64(uint64(held.stamp.FileSizeHigh)<<32 | uint64(held.stamp.FileSizeLow))
		held.Bytes, err = readApplicationManifestResource(held.file, size)
		if err != nil {
			return nil, err
		}
		held.Panel, err = readApplicationPanelResource(held.file, size)
	} else {
		held.ImageSHA256, held.ImageSize, err = applicationHeldPin(ctx, held)
	}
	if err != nil {
		return nil, err
	}
	if err = held.Recheck(ctx); err != nil {
		return nil, err
	}
	return held, nil
}
