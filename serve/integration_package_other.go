//go:build !windows

package main

import (
	"context"

	identity "github.com/openabstractions/abstraction-identity"
)

// accountPackageAdmitted admits no unsigned account image on this platform:
// its developer-machine check does not exist yet.
func accountPackageAdmitted(context.Context, *heldApplicationManifest) error {
	return errApplicationManifestUnsupported
}

// integrationCopyTrusted trusts no account copy on this platform.
func integrationCopyTrusted(context.Context, *heldApplicationManifest) error {
	return errApplicationManifestUnsupported
}

// integrationCopyVersion reads no version on this platform; macOS will read
// CFBundleVersion.
func integrationCopyVersion(context.Context, *heldApplicationManifest) (identity.FileVersion, bool, error) {
	return identity.FileVersion{}, false, nil
}
