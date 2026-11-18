package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
)

// protectedNameTrust reports nil when bytes held lists are vouched for: they
// equal a program of the runtime's machine-owned install, or a machine-owned
// catalog lists them at or above the floor. Linux has no program signature.
func protectedNameTrust(ctx context.Context, held *heldApplicationManifest) error {
	if held == nil || held.file == nil {
		return errors.Join(errImageUntrusted, errors.New("applications: no image is held"))
	}
	info, err := held.file.Stat()
	if err != nil {
		return err
	}
	digest := held.ImageSHA256
	if digest == "" {
		sum := sha256.New()
		if n, err := io.Copy(sum, io.NewSectionReader(held.file, 0, info.Size()+1)); err != nil || n != info.Size() {
			return errors.Join(err, errors.New("applications: the image changed while read"))
		}
		digest = hex.EncodeToString(sum.Sum(nil))
	}
	return bytesVouched(ctx, digest, info.Size())
}

// programImageTrust is the trust check of program's bytes, read through one
// held descriptor. A per-account copy in <config>/agent-integrations is
// vouched for by its bytes, wherever it lies.
func programImageTrust(ctx context.Context, program string) error {
	return programBytesVouched(ctx, program)
}

// agentImageVouched is the trust check of a verified agent image, from the
// digest read through its held descriptor.
func agentImageVouched(ctx context.Context, image applicationAgentImage) error {
	return bytesVouched(ctx, image.Hash, image.imageSize)
}
