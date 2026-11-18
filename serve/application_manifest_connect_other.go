//go:build !windows && !(darwin && cgo)

package main

import (
	"context"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

func holdManifestConnectHost(context.Context, *registration.AgentHost) (*oasetup.HeldApplicationManifest, applicationV3Source, error) {
	return nil, applicationV3Source{}, oasetup.ErrApplicationManifestUnsupported
}
