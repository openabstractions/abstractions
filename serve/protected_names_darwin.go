package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"syscall"
)

// runtimeTeamID reads the running runtime's own Team ID through
// SecCodeCopySelf: the Team ID of its valid signature anchored to Apple, or
// "" when it has none (a preview signed ad hoc, or unsigned). Tests replace
// it.
var runtimeTeamID = func() (string, error) {
	signer, err := runtimeSelfSigner()
	return signer.team, err
}

// heldSameSigner reports held's image carries the running runtime's signer
// (standingSameSignerHeld): its Developer ID team, or the listed development
// certificate a development build carries. Tests replace it.
var heldSameSigner = func(held *oasetup.HeldApplicationManifest) bool {
	f := held.File
	if f == nil {
		f = held.Image.File()
	}
	return f != nil && standingSameSignerHeld(f)
}

// protectedNameTrust reports nil when held's bytes are vouched for: the
// image carries the runtime's own signer, or its bytes equal a program of
// the runtime's admin-owned install, or bytes a machine-owned catalog lists.
// An ad hoc or unsigned runtime vouches by its install and catalogs alone.
func protectedNameTrust(ctx context.Context, held *oasetup.HeldApplicationManifest) error {
	if held != nil && heldSameSigner(held) {
		return nil
	}
	if held == nil || held.Program == "" {
		return errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: no image is held"))
	}
	if err := programBytesVouched(ctx, held.Program); err == nil || readingOf(err) != trustKnownUntrusted {
		return err
	}
	return errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: the image carries neither the runtime's signer nor vouched bytes"))
}

// holdTrustImage holds program's image, without following a final link,
// for the trust check of an image that need not carry a sealed manifest.
func holdTrustImage(_ context.Context, program string) (*oasetup.HeldApplicationManifest, error) {
	f, err := os.OpenFile(program, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: the program is not a regular file"), err)
	}
	return &oasetup.HeldApplicationManifest{File: f, Program: program}, nil
}

// programImageTrust is the trust check of program's image, read for the
// check. A missing image is known untrusted.
func programImageTrust(ctx context.Context, program string) error {
	held, err := holdTrustImage(ctx, program)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(oasetup.ErrImageUntrusted, err)
	}
	if err != nil {
		return err
	}
	defer func() { _ = held.Close() }()
	return protectedNameTrust(ctx, held)
}

// agentImageVouched is the trust check of a verified agent image: its digest,
// read through the held descriptor, or its signature.
func agentImageVouched(ctx context.Context, image applicationAgentImage) error {
	if bytesVouched(ctx, image.Hash, image.imageSize) == nil {
		return nil
	}
	return programImageTrust(ctx, image.Program)
}
