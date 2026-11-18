//go:build !windows

package main

import (
	"context"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
)

func observeShippedRegistrationImageCause(context.Context, string, *applicationV3Source, engineImageStanding) (registration.Verification, *applicationV3Source, func() error, func() error, shippedImageAdmission) {
	return 0, nil, nil, nil, shippedImageAdmission{cause: "shipped:outside"}
}

// engineImageStanding is the Windows image check's installation standing.
type engineImageStanding struct {
	installed, protectedPackage bool
}

func registryHeldImageToolsRelative(context.Context, *oasetup.HeldApplicationManifest) (string, error) {
	return "", oasetup.ErrApplicationManifestUnsupported
}
