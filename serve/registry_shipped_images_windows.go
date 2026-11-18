//go:build windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	"errors"

	"path/filepath"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// engineImageStanding is what the installation says about a changed
// program: installed is an installation declaration with product standing
// naming it (runtimeProviders.installedWithStanding), and protectedPackage
// is the program of an engine package whose root stands in the protected
// engines folder (runtimeProviders.protectedPackageProgram).
type engineImageStanding struct {
	installed, protectedPackage bool
}

// The returned hold spans the registration CAS. Every authority fact, including
// the digest and FileKey, belongs to the same write/delete-excluding image.
// standing reports that an installation declaration with product standing
// names program (runtimeProviders.installedWithStanding).
func observeShippedRegistrationImageCause(ctx context.Context, program string, prior *applicationV3Source, standing engineImageStanding) (registration.Verification, *applicationV3Source, func() error, func() error, shippedImageAdmission) {
	admission := shippedImageAdmission{}
	v, s, r, c := observeShippedRegistrationImageAtCause(ctx, program, prior, oasetup.CurrentImageName, shippedProviderImages, standing, &admission)
	return v, s, r, c, admission
}

func observeShippedRegistrationImageAt(ctx context.Context, program string, prior *applicationV3Source, executable, encoded string) (registration.Verification, *applicationV3Source, func() error, func() error) {
	return observeShippedRegistrationImageAtCause(ctx, program, prior, func() (string, error) { return executable, nil }, encoded, engineImageStanding{}, nil)
}

// A name the embedded roster lists rebinds by its digest. A name the roster
// lacks, the program an engine MSI builds, rebinds by folder and signer when
// an installation declaration with product standing names it
// (RULING-2026-12-06-engine-image-continuity).
func observeShippedRegistrationImageAtCause(ctx context.Context, program string, prior *applicationV3Source, current func() (string, error), encoded string, standing engineImageStanding, admission *shippedImageAdmission) (registration.Verification, *applicationV3Source, func() error, func() error) {
	setCause := func(value string) {
		if admission != nil {
			admission.cause = value
		}
	}
	refused := func() (registration.Verification, *applicationV3Source, func() error, func() error) {
		return 0, nil, nil, nil
	}
	setCause("identity:unavailable")
	runtimeImage, err := oasetup.OpenRunningImage(ctx, current)
	if err != nil {
		return refused()
	}
	accepted := false
	defer func() {
		if !accepted {
			runtimeImage.Close()
		}
	}()
	folder, err := fileid.Open(ctx, fileid.Self, filepath.Dir(runtimeImage.Program), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return refused()
	}
	defer func() {
		if !accepted {
			folder.Close()
		}
	}()
	held, err := oasetup.OpenHeldApplicationImage(ctx, fileid.Self, program)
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
	if !rostered && !standing.installed {
		setCause("shipped:unrecorded")
		return refused()
	}
	digest := ""
	if rostered {
		if digest, err = oasetup.RegistryHeldImageSHA256(ctx, held); err != nil {
			return refused()
		}
		if digest != expected {
			if held.Recheck(ctx) == nil {
				setCause("shipped:hash-mismatch")
			}
			return refused()
		}
	}
	code, proof, err := verifyRegistryHeldImage(held.File, nil)
	if err != nil || !registrationProgramCodeAccepted(code, proof) {
		return refused()
	}
	runtimeCode, runtimeProof, err := verifyRegistryHeldImage(runtimeImage.File, nil)
	if err != nil || !registrationProgramCodeAccepted(runtimeCode, runtimeProof) {
		return refused()
	}
	var ordinary, core bool
	if rostered {
		ordinary = !prior.MachineCore && shippedPublisherContinuous(prior, code, proof, runtimeCode, runtimeProof)
		core = admission != nil && observeMachineCoreImage(ctx, runtimeImage.HeldApplicationManifest, held) == nil
	} else {
		setCause("shipped:unrecorded")
		ordinary = engineImageContinuous(ctx, program, prior, held, code, proof, runtimeImage, runtimeCode, runtimeProof, standing.protectedPackage)
	}
	if !core && !ordinary {
		return refused()
	}
	// An unsigned image is admitted by its bytes: the record carries their
	// digest, without which a launch reads the image as changed.
	if proof == identity.ProofUnsigned && digest == "" {
		if digest, err = oasetup.RegistryHeldImageSHA256(ctx, held); err != nil {
			return refused()
		}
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
	source := &applicationV3Source{Program: program, FileKey: held.Key, Code: code, Proof: proof}
	if proof == identity.ProofUnsigned {
		source.ImageSHA256 = digest
	}
	return verification, source, func() error {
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
//
// The program of an engine package whose root stands in the protected
// engines folder needs no runtime publisher: it continues when it and its
// prior image are ProofBound by the same maker, whoever that maker is, or
// both are unsigned and the program passes the administrator-only check
// (protectedPackageImageContinuous). Any other change of signer, and a
// signed program now unsigned, waits for the person's review. An unsigned
// program recorded at the same path continues as a program the runtime's
// own publisher signed when the program and its file pass the
// administrator-only and machine owner checks.
func engineImageContinuous(ctx context.Context, program string, prior *applicationV3Source, held *oasetup.HeldApplicationManifest, code identity.Code, proof identity.Proof, runtimeImage *oasetup.RunningImageHold, runtimeCode identity.Code, runtimeProof identity.Proof, protectedPackage bool) bool {
	if protectedPackage && prior.Proof == identity.ProofUnsigned && proof == identity.ProofBound {
		return runtimeProof == identity.ProofBound && sameShippedPublisher(runtimeCode, code) &&
			identity.SameSubjectProgram(prior.Program, program) && standingSameSigner(program) && integrationMachineCheck(program) == nil &&
			held.File != nil && held.Stamp.NumberOfLinks == 1 && held.Recheck(ctx) == nil && oasetup.HeldImageMachineOwned(held.File, program) == nil
	}
	if protectedPackage {
		return protectedPackageImageContinuous(ctx, program, prior, held, code, proof)
	}
	if proof != identity.ProofBound || prior.Proof != identity.ProofBound || !samePriorPublisher(prior.Code, code) {
		return false
	}
	if runtimeProof != identity.ProofBound || !sameShippedPublisher(runtimeCode, code) {
		return false
	}
	if product.Protected(filepath.Dir(runtimeImage.Program), standingInstallFolders()) {
		return machineOwnedImage(ctx, held) == nil
	}
	return true
}

// protectedPackageImageContinuous is the one continuity check of a replaced
// program in an engine package root in the administrator-only engines
// folder, for the registry and for the rights settle at a start alike. It
// continues when the new image and the recorded one are ProofBound by the
// same maker and the file passes the machine owner check, or when both are
// unsigned and the program passes the administrator-only check the package
// takeover uses. Every other change waits for the person's review.
func protectedPackageImageContinuous(ctx context.Context, program string, prior *applicationV3Source, held *oasetup.HeldApplicationManifest, code identity.Code, proof identity.Proof) bool {
	switch {
	case proof == identity.ProofBound && prior.Proof == identity.ProofBound && samePriorPublisher(prior.Code, code):
		return held.File != nil && held.Stamp.NumberOfLinks == 1 && held.Recheck(ctx) == nil && oasetup.HeldImageMachineOwned(held.File, program) == nil
	case proof == identity.ProofUnsigned && prior.Proof == identity.ProofUnsigned:
		return held.Recheck(ctx) == nil && integrationMachineCheck(program) == nil
	}
	return false
}

// The review owner uses this same native containment proof on its already-held
// image, both at capture and immediately before consuming a person's answer.
func registryHeldImageToolsRelative(ctx context.Context, held *oasetup.HeldApplicationManifest) (string, error) {
	runtimeImage, err := oasetup.OpenRunningImage(ctx, oasetup.CurrentImageName)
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

func registryHeldImageToolsRelativeAt(ctx context.Context, held *oasetup.HeldApplicationManifest, runtimeImage *oasetup.RunningImageHold) (string, error) {
	folder, err := fileid.Open(ctx, fileid.Self, filepath.Dir(runtimeImage.Program), fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return "", err
	}
	defer folder.Close()
	return registryHeldImageToolsRelativeTo(ctx, held, folder)
}

func registryHeldImageToolsRelativeTo(ctx context.Context, held *oasetup.HeldApplicationManifest, folder fileid.Handle) (string, error) {
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	from, err := fileid.FromFile(ctx, held.File)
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
	if named.FileID().Key() != held.Key {
		return "", errors.New("shipped:outside")
	}
	if err := held.Recheck(ctx); err != nil {
		return "", err
	}
	return name, nil
}
