//go:build !windows

package main

import (
	"context"
	"fmt"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

func holdInstalledConnectionHost(_ context.Context, connection installedAgentConnection) (fwire.ApplicationDescriptor, agentImage, bool, error) {
	return fwire.ApplicationDescriptor{}, nil, false, fmt.Errorf("installed %s connection is available on Windows", connection.title)
}
