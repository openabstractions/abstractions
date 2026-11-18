//go:build !windows

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	identity "github.com/openabstractions/abstraction-identity"
)

// accountPackageAdmitted admits no unsigned account image on this platform:
// its developer-machine check does not exist yet.
func accountPackageAdmitted(context.Context, *oasetup.HeldApplicationManifest) error {
	return oasetup.ErrApplicationManifestUnsupported
}

// integrationCopyTrusted trusts no account copy on this platform.
func integrationCopyTrusted(context.Context, *oasetup.HeldApplicationManifest) error {
	return oasetup.ErrApplicationManifestUnsupported
}

// integrationCopyVersion reads no version on this platform; macOS will read
// CFBundleVersion.
func integrationCopyVersion(context.Context, *oasetup.HeldApplicationManifest) (identity.FileVersion, bool, error) {
	return identity.FileVersion{}, false, nil
}
