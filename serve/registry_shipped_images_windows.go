//go:build windows

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The returned hold spans the registration CAS. Every authority fact, including
// the digest and FileKey, belongs to the same write/delete-excluding image.
// standing reports that an installation declaration with product standing
// names program (runtimeProviders.installedWithStanding).
func observeShippedRegistrationImageCause(ctx context.Context, program string, prior *applicationV3Source, standing bool) (registration.Verification, *applicationV3Source, func() error, func() error, shippedImageAdmission) {
	admission := shippedImageAdmission{}
	v, s, r, c := observeShippedRegistrationImageAtCause(ctx, program, prior, currentImageName, shippedProviderImages, standing, &admission)
	return v, s, r, c, admission
}

func observeShippedRegistrationImageAt(ctx context.Context, program string, prior *applicationV3Source, executable, encoded string) (registration.Verification, *applicationV3Source, func() error, func() error) {
	return observeShippedRegistrationImageAtCause(ctx, program, prior, func() (string, error) { return executable, nil }, encoded, false, nil)
}

// A name the embedded roster lists rebinds by its digest. A name the roster
// lacks, the program an engine MSI builds, rebinds by folder and signer when
// an installation declaration with product standing names it
// (RULING-2026-12-06-engine-image-continuity).
func observeShippedRegistrationImageAtCause(ctx context.Context, program string, prior *applicationV3Source, current func() (string, error), encoded string, standing bool, admission *shippedImageAdmission) (registration.Verification, *applicationV3Source, func() error, func() error) {
	setCause := func(value string) {
		if admission != nil {
			admission.cause = value
		}
	}
	refused := func() (registration.Verification, *applicationV3Source, func() error, func() error) {
		return 0, nil, nil, nil
	}
	setCause("identity:unavailable")
	runtimeImage, err := openRunningImage(ctx, current)
	if err != nil {
		return refused()
	}
	accepted := false
	defer func() {
		if !accepted {
			runtimeImage.Close()
		}
	}()
	folder, err := fileid.Open(ctx, fileid.Self, filepath.Dir(runtimeImage.program), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return refused()
	}
	defer func() {
		if !accepted {
			folder.Close()
		}
	}()
	held, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return refused()
	}
	defer func() {
		if !accepted {
			held.Close()
		}
	}()
	setCause("shipped:outside")
	name, err := registryHeldImageToolsRelativeTo(ctx, held, folder)
	if err != nil {
		return refused()
	}
	setCause("identity:unavailable")
	record, err := parseShippedProviderImages(encoded)
	if err != nil || prior == nil {
		if err == nil {
			setCause("shipped:unrecorded")
		}
		return refused()
	}
	expected, rostered := record[name]
	if !rostered && !standing {
		setCause("shipped:unrecorded")
		return refused()
	}
	digest := ""
	if rostered {
		if digest, err = registryHeldImageSHA256(ctx, held); err != nil {
			return refused()
		}
		if digest != expected {
			if held.Recheck(ctx) == nil {
				setCause("shipped:hash-mismatch")
			}
			return refused()
		}
	}
	code, proof, err := verifyRegistryHeldImage(held.file, nil)
	if err != nil || !registrationProgramCodeAccepted(code, proof) {
		return refused()
	}
	runtimeCode, runtimeProof, err := verifyRegistryHeldImage(runtimeImage.file, nil)
	if err != nil || !registrationProgramCodeAccepted(runtimeCode, runtimeProof) {
		return refused()
	}
	var ordinary, core bool
	if rostered {
		ordinary = !prior.MachineCore && shippedPublisherContinuous(prior, code, proof, runtimeCode, runtimeProof)
		core = admission != nil && observeMachineCoreImage(ctx, runtimeImage.heldApplicationManifest, held) == nil
	} else {
		setCause("shipped:unrecorded")
		ordinary = engineImageContinuous(ctx, prior, held, code, proof, runtimeImage, runtimeCode, runtimeProof)
	}
	if !core && !ordinary {
		return refused()
	}
	if held.Recheck(ctx) != nil || runtimeImage.Recheck(ctx) != nil {
		return refused()
	}
	verification := registration.VerificationUnverified
	if code.Trusted && proof == identity.ProofBound {
		verification = registration.VerificationVerified
	}
	if admission != nil {
		admission.ordinary = ordinary
		if core {
			admission.machineDigest = digest
			admission.recheckMachine = func() error { return confirmMachineCoreImage(ctx, runtimeImage, held) }
		}
	}
	accepted = true
	return verification, &applicationV3Source{Program: program, FileKey: held.key, Code: code, Proof: proof}, func() error {
		if err := runtimeImage.Recheck(ctx); err != nil {
			return err
		}
		return held.Recheck(ctx)
	}, func() error { return errors.Join(held.Close(), folder.Close(), runtimeImage.Close()) }
}

// engineImageContinuous is the signer and folder check for a changed engine
// image the roster lacks. The image, the prior image and the running runtime
// are each trusted, ProofBound and share one publisher. In a protected folder
// the image file also passes the machine owner check.
func engineImageContinuous(ctx context.Context, prior *applicationV3Source, held *heldApplicationManifest, code identity.Code, proof identity.Proof, runtimeImage *runningImageHold, runtimeCode identity.Code, runtimeProof identity.Proof) bool {
	if proof != identity.ProofBound || runtimeProof != identity.ProofBound || prior.Proof != identity.ProofBound ||
		!samePriorPublisher(prior.Code, code) || !sameShippedPublisher(runtimeCode, code) {
		return false
	}
	if product.Protected(filepath.Dir(runtimeImage.program), standingInstallFolders()) {
		return machineOwnedImage(ctx, held) == nil
	}
	return true
}

// The review owner uses this same native containment proof on its already-held
// image, both at capture and immediately before consuming a person's answer.
func registryHeldImageToolsRelative(ctx context.Context, held *heldApplicationManifest) (string, error) {
	runtimeImage, err := openRunningImage(ctx, currentImageName)
	if err != nil {
		return "", err
	}
	defer runtimeImage.Close()
	name, err := registryHeldImageToolsRelativeAt(ctx, held, runtimeImage)
	if err != nil {
		return "", err
	}
	if err := runtimeImage.Recheck(ctx); err != nil {
		return "", err
	}
	return name, nil
}

func registryHeldImageToolsRelativeAt(ctx context.Context, held *heldApplicationManifest, runtimeImage *runningImageHold) (string, error) {
	folder, err := fileid.Open(ctx, fileid.Self, filepath.Dir(runtimeImage.program), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return "", err
	}
	defer folder.Close()
	return registryHeldImageToolsRelativeTo(ctx, held, folder)
}

func registryHeldImageToolsRelativeTo(ctx context.Context, held *heldApplicationManifest, folder fileid.Handle) (string, error) {
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	from, err := fileid.FromFile(ctx, held.file)
	if err != nil {
		return "", err
	}
	defer from.Close()
	relation, err := from.Relate(folder)
	if err != nil {
		return "", err
	}
	if relation.Kind != fileid.RelationInside || relation.MultiName {
		return "", errors.New("shipped:outside")
	}
	name := filepath.ToSlash(relation.Rel)
	// Beneath must name the same held file; no lexical containment or reopened bytes.
	named, err := folder.Beneath(name, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return "", err
	}
	defer named.Close()
	if named.FileID().Key() != held.key {
		return "", errors.New("shipped:outside")
	}
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	return name, nil
}

// registryHeldImageSHA256 never reopens a locator. Callers retain this image
// through their conditional effect, and recheck the same hold at that boundary.
func registryHeldImageSHA256(ctx context.Context, held *heldApplicationManifest) (string, error) {
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(held.file, 0, int64(uint64(held.stamp.FileSizeHigh)<<32|uint64(held.stamp.FileSizeLow)))); err != nil {
		return "", err
	}
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

// matchesEmbeddedShippedImage recognizes an existing deployment for recipe
// projection. It does not rebind registrations, permissions or startup state.
func matchesEmbeddedShippedImage(ctx context.Context, program, fileKey string, current func() (string, error), embedded string) bool {
	record, err := parseShippedProviderImages(embedded)
	if err != nil || len(record) == 0 {
		return false
	}
	held, err := openRegistryProgramImage(ctx, fileid.Self, program)
	if err != nil {
		return false
	}
	defer held.Close()
	if held.key != fileKey {
		return false
	}
	runtimeImage, err := openRunningImage(ctx, current)
	if err != nil {
		return false
	}
	defer runtimeImage.Close()
	name, err := registryHeldImageToolsRelativeAt(ctx, held, runtimeImage)
	if err != nil || record[name] == "" {
		return false
	}
	digest, err := registryHeldImageSHA256(ctx, held)
	return err == nil && digest == record[name] && runtimeImage.Recheck(ctx) == nil
}
