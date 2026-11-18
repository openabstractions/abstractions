package main

import (
	"context"
	"errors"
	"io/fs"
	"syscall"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// accountPackageAdmitted reports nil when an unsigned image in the account's
// integrations folder may register: this runtime is a developer machine's, and
// the image carries OpenAbstractions' release signer or a package catalog lists
// it.
func accountPackageAdmitted(ctx context.Context, held *heldApplicationManifest) error {
	runtime, authority, err := holdRuntimeAuthority(ctx)
	if err != nil {
		return err
	}
	runtimeVersion, runtimeVersioned, _ := packageVersion(runtime.file)
	if err := runtime.Close(); err != nil {
		return err
	}
	if !authority.developer {
		return errors.New("this runtime registers only signed images from the account's integrations folder")
	}
	err = accountPackageTrusted(ctx, held)
	if err == nil {
		return nil
	}
	if version, versioned, _ := packageVersion(held.file); versioned && runtimeVersioned && version.Compare(runtimeVersion) > 0 {
		return errors.Join(errNeedsNewerCore, err)
	}
	return err
}

// integrationCopyTrusted reports nil when the held image of an account copy has
// this runtime's authority: the runtime's own P-06 key on a signed runtime,
// OpenAbstractions' release pair or a package catalog on a developer machine's.
// Only such a copy takes part in the version rule against a machine copy.
func integrationCopyTrusted(ctx context.Context, held *heldApplicationManifest) error {
	runtime, authority, err := holdRuntimeAuthority(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = runtime.Close() }()
	return authority.trusts(ctx, held)
}

// integrationCopyVersion is the held image's own version, for choosing
// between a machine and an account copy of one app. A catalog not read now
// answers its unread cause: the version is not known.
func integrationCopyVersion(ctx context.Context, held *heldApplicationManifest) (identity.FileVersion, bool, error) {
	if held.ImageSHA256 != "" {
		catalogs := readPackageCatalogs(ctx)
		if version, ok := catalogs.versionOf(held.ImageSHA256); ok {
			return version, true, nil
		}
		if catalogs.unread != nil {
			return identity.FileVersion{}, false, catalogs.unread
		}
	}
	version, versioned, err := packageVersion(held.file)
	return version, versioned && err == nil, nil
}

// protectedNameTrust reports nil when held has this runtime's authority, the
// trust a protected name needs.
func protectedNameTrust(ctx context.Context, held *heldApplicationManifest) error {
	return integrationCopyTrusted(ctx, held)
}

// Transient causes of a trust check that cannot answer now: a file another
// process or a scanner holds, a revocation source that is offline or not
// cached, and an image that is being replaced while OpenAbstractions
// restarts.
var transientTrustErrnos = []syscall.Errno{
	windows.ERROR_SHARING_VIOLATION,
	windows.ERROR_LOCK_VIOLATION,
	windows.ERROR_DELETE_PENDING,
	syscall.Errno(0x80092013), // CRYPT_E_REVOCATION_OFFLINE
	syscall.Errno(0x80092012), // CRYPT_E_NO_REVOCATION_CHECK
	syscall.Errno(0x800B010E), // CERT_E_REVOCATION_FAILURE
}

func transientTrustCause(err error) bool {
	for _, errno := range transientTrustErrnos {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// protectedLegacyNameAdmits is protectedNameAdmits for an applications@2
// descriptor, which names its program instead of holding it: the program's
// image is held here for the check.
func (d *applicationDirectory) protectedLegacyNameAdmits(ctx context.Context, program, name string) error {
	if !protectedName(name) {
		return nil
	}
	if decided, err := placementDecides(program, name); decided {
		return err
	}
	return d.protectedNameWaits(ctx, program, name, func(ctx context.Context) error { return d.programTrust(ctx, program) })
}

// programImageTrust is the trust check of program's image, held for the
// check. A missing image is known untrusted.
func programImageTrust(ctx context.Context, program string) error {
	held, err := holdTrustImage(ctx, program)
	if errors.Is(err, fs.ErrNotExist) {
		return errors.Join(errImageUntrusted, err)
	}
	if err != nil {
		return err
	}
	defer func() { _ = held.Close() }()
	return protectedNameTrust(ctx, held)
}

// holdTrustImage holds program's image with its signer read, as
// openSignedApplicationManifest does, for an image that need not carry an
// application manifest.
func holdTrustImage(ctx context.Context, program string) (_ *heldApplicationManifest, err error) {
	h, err := openHeldApplicationImage(ctx, fileid.Self, program)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, h.Close())
		}
	}()
	if h.Code, h.Proof, h.publisherKey, err = applicationImagePublisher(h.file, h.program); err != nil {
		return nil, err
	}
	h.Signed = heldSigned(h)
	if !h.Signed {
		if h.ImageSHA256, err = registryHeldImageSHA256(ctx, h); err != nil {
			return nil, err
		}
		h.ImageSize = int64(uint64(h.stamp.FileSizeHigh)<<32 | uint64(h.stamp.FileSizeLow))
	}
	return h, h.Recheck(ctx)
}

// knownTrustedBefore reports whether held is an image OA's store pinned and
// its source still vouches for: its SHA-256, computed now from the held
// image, equals the registration's pin, and it lies in the machine
// integrations folder or a current package catalog lists it at or above the
// newest floor.
func knownTrustedBefore(ctx context.Context, held *heldApplicationManifest, f applicationV3ManifestFile) bool {
	if held == nil || held.file == nil || f.Image == "" {
		return false
	}
	digest, err := registryHeldImageSHA256(ctx, held)
	if err != nil || digest != f.Image {
		return false
	}
	if inMachineIntegrations(held.program) {
		return true
	}
	return readPackageCatalogs(ctx).vouch(digest) == nil
}

// agentImageVouched is the trust check of a verified agent image, read by
// its verification through the hold that verified its signature and bytes.
// An image read without that hold is known untrusted.
func agentImageVouched(_ context.Context, image applicationAgentImage) error {
	if !image.trustRead {
		return errors.Join(errImageUntrusted, errors.New("applications: the agent image's trust was not read through its hold"))
	}
	return image.heldTrust
}
