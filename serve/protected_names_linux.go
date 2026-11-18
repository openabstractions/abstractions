package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"

	"github.com/openabstractions/abstraction-identity/fileid"
)

// protectedNameTrust reports nil when held carries the running runtime's
// authority: the release signature with the runtime's subject, or the
// developer certificate that signs the runtime.
func protectedNameTrust(ctx context.Context, held *oasetup.HeldApplicationManifest) error {
	if held == nil || held.File == nil {
		return errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: no image is held"))
	}
	return runtimeAuthorityTrusts(ctx, held)
}

// runtimeAuthorityTrusts reports nil when held carries the running
// runtime's authority.
func runtimeAuthorityTrusts(ctx context.Context, held *oasetup.HeldApplicationManifest) error {
	runtime, authority, err := oasetup.HoldRuntimeAuthority(ctx)
	if err != nil {
		return err
	}
	defer runtime.Close()
	return authority.Trusts(ctx, held)
}

// programImageTrust is the trust check of program's image, held for the
// check. A missing image is known untrusted.
func programImageTrust(ctx context.Context, program string) error {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
	if errors.Is(err, os.ErrNotExist) {
		return errors.Join(oasetup.ErrImageUntrusted, err)
	}
	if err != nil {
		return err
	}
	defer held.Close()
	return protectedNameTrust(ctx, held)
}

// agentImageVouched is the trust check of a verified agent image: the
// image at its path, held again, must still have the verified digest and
// carry the runtime's authority.
func agentImageVouched(ctx context.Context, image applicationAgentImage) error {
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, image.Program)
	if errors.Is(err, os.ErrNotExist) {
		return errors.Join(oasetup.ErrImageUntrusted, err)
	}
	if err != nil {
		return err
	}
	defer held.Close()
	digest, size, err := oasetup.ApplicationHeldPin(ctx, held)
	if err != nil {
		return err
	}
	if digest != image.Hash || size != image.imageSize {
		return errors.Join(oasetup.ErrImageUntrusted, errors.New("applications: the image changed since it was verified"))
	}
	return runtimeAuthorityTrusts(ctx, held)
}

// packageCatalogFolder is "": a Linux install has no catalogs folder.
func packageCatalogFolder() string { return "" }
