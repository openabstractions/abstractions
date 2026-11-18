package main

import (
	"context"
	"errors"
	"log"

	identity "github.com/openabstractions/abstraction-identity"
	"golang.org/x/sys/windows"
)

// runtimeAuthority is the authority the running runtime's own image has, which
// a declaring image must share before the runtime trusts its declaration. A
// signed runtime has its P-06 key. An unsigned runtime that DeveloperMachine
// admits on its held image has the machine's administrator. Any other runtime
// has none.
type runtimeAuthority struct {
	key, issuer string
	developer   bool
}

// trustsDeclarations reports whether a runs any declaration at all.
func (a runtimeAuthority) trustsDeclarations() bool { return a.key != "" || a.developer }

// runtimeImageName names the running runtime's image, and packageVersion
// reads an app package's own version; tests replace them.
var (
	runtimeImageName = currentImageName
	packageVersion   = identity.HeldFileVersion
)

// holdRuntimeAuthority holds the running image and reads its authority from
// that held image, never from a path it was told. The caller owns the hold.
func holdRuntimeAuthority(ctx context.Context) (*runningImageHold, runtimeAuthority, error) {
	runtime, key, err := holdRunningImageSigner(ctx, runtimeImageName, true)
	if err != nil {
		return nil, runtimeAuthority{}, err
	}
	if key != "" {
		_, _, keys, err := identity.VerifyHeldFileSigner(runtime.file, nil)
		if err != nil || keys.Publisher != key || keys.Issuer == "" {
			_ = runtime.Close()
			return nil, runtimeAuthority{}, errors.Join(errors.New("applications: the runtime's issuer key could not be read"), err)
		}
		return runtime, runtimeAuthority{key: key, issuer: keys.Issuer}, nil
	}
	if err := identity.DeveloperMachine(windows.Handle(runtime.file.Fd())); err != nil {
		log.Printf("applications: this runtime is unsigned and is not a developer machine's build (%v), so it trusts no app's declaration", err)
		return runtime, runtimeAuthority{}, nil
	}
	return runtime, runtimeAuthority{developer: true}, nil
}

// trusts reports nil when the held declaring image has the runtime's
// authority. A signed runtime needs its own P-06 key on an embedded
// signature. A developer machine's runtime trusts an image inside the same
// install folder, with it and every folder above it machine-owned, that
// carries an embedded signature with a P-06 key or DeveloperMachine's
// admission. It also trusts a per-account app package that carries
// OpenAbstractions' own release signer, or whose held image's SHA-256 a
// package catalog lists at or above the catalogs' floor (per-account
// packages 1 and 2, conditions 9 and 10).
func (a runtimeAuthority) trusts(ctx context.Context, declaring *heldApplicationManifest) error {
	if declaring == nil || declaring.file == nil {
		return errors.New("applications: no declaring image is held")
	}
	signed := declaring.Signed && !declaring.Code.Catalog && declaring.publisherKey != ""
	switch {
	case a.key != "":
		if signed && declaring.publisherKey == a.key {
			// The issuer key is compared as well as the P-06 key.
			if _, _, keys, err := identity.VerifyHeldFileSigner(declaring.file, nil); err == nil && keys.Publisher == a.key && keys.Issuer == a.issuer {
				return nil
			}
		}
		return errors.Join(errImageUntrusted, errors.New("applications: the declaring image does not carry the runtime's release key"))
	case a.developer:
		handle := windows.Handle(declaring.file.Fd())
		installErr := identity.InstallFolderImage(handle)
		if installErr == nil {
			if signed {
				return nil
			}
			if err := identity.DeveloperMachine(handle); err != nil {
				return errors.Join(errImageUntrusted, errors.New("applications: the unsigned declaring image is not a developer machine's build"), err)
			}
			return nil
		}
		if err := accountPackageTrusted(ctx, declaring); err != nil {
			return errors.Join(errors.New("applications: the declaring image is outside OpenAbstractions' machine-owned install folder"), installErr, err)
		}
		return nil
	}
	return errors.Join(errImageUntrusted, errors.New("applications: this runtime trusts no app's declaration"))
}

// accountPackageTrusted reports nil when a declaring image outside the
// install folder is an app package the machine's administrator or
// OpenAbstractions' release vouches for.
func accountPackageTrusted(ctx context.Context, declaring *heldApplicationManifest) error {
	// The keys are set only for an embedded signature Windows accepted
	// under a machine root.
	if _, _, keys, err := identity.VerifyHeldFileSigner(declaring.file, nil); err == nil && oaReleaseSigner(keys) {
		return nil
	}
	digest := declaring.ImageSHA256
	if digest == "" {
		var err error
		if digest, err = registryHeldImageSHA256(ctx, declaring); err != nil {
			return err
		}
	}
	switch err := readPackageCatalogs(ctx).vouch(digest); {
	case err == nil:
		return nil
	case errors.Is(err, errCatalogUnread):
		// Not known now: neither trusted nor untrusted.
		return err
	}
	return errors.Join(errImageUntrusted, errors.New("applications: no package catalog lists the image at or above its floor, and it carries no OpenAbstractions release signature"))
}
