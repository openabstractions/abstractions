package main

import (
	"context"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

func holdManifestConnectHost(ctx context.Context, host *registration.AgentHost) (*heldApplicationManifest, applicationV3Source, error) {
	local, err := layout.AccountData()
	if err != nil {
		return nil, applicationV3Source{}, err
	}
	return holdDeclaredBoxHostUnder(ctx, host, local)
}
