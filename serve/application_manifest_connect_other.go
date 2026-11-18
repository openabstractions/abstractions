//go:build !windows

package main

import (
	"context"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

func holdManifestConnectHost(context.Context, *registration.AgentHost) (*heldApplicationManifest, applicationV3Source, error) {
	return nil, applicationV3Source{}, errApplicationManifestUnsupported
}
