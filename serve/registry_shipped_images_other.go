//go:build !windows

package main

import (
	"context"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

func observeShippedRegistrationImageCause(context.Context, string, *applicationV3Source, bool) (registration.Verification, *applicationV3Source, func() error, func() error, shippedImageAdmission) {
	return 0, nil, nil, nil, shippedImageAdmission{cause: "shipped:outside"}
}

func registryHeldImageToolsRelative(context.Context, *heldApplicationManifest) (string, error) {
	return "", errApplicationManifestUnsupported
}

func registryHeldImageSHA256(context.Context, *heldApplicationManifest) (string, error) {
	return "", errApplicationManifestUnsupported
}

func matchesEmbeddedShippedImage(context.Context, string, string, func() (string, error), string) bool {
	return false
}
