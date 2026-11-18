//go:build !windows && !darwin && !linux

package main

import (
	"context"

	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

// protectedNameTrust trusts no image on this platform.
func protectedNameTrust(context.Context, *oasetup.HeldApplicationManifest) error {
	return errImageUntrusted
}

func transientTrustCause(error) bool { return false }

func (d *applicationDirectory) protectedLegacyNameAdmits(context.Context, string, string) error {
	return nil
}

func knownTrustedBefore(context.Context, *oasetup.HeldApplicationManifest, applicationV3ManifestFile) bool {
	return false
}

func programImageTrust(context.Context, string) error { return nil }

func agentImageVouched(context.Context, applicationAgentImage) error { return nil }

func packageCatalogFolder() string { return "" }
