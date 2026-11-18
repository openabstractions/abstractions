package main

import (
	"context"
	"fmt"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// preparePhysicalIntegrationImage is the helper the agent's plugin starts:
// the one its integration MSI installed in the admin integrations folder,
// chosen as every Connect chooses it.
func preparePhysicalIntegrationImage(ctx context.Context, party setup.AgentParty) (installerIntegrationImage, error) {
	return installedIntegrationImage(ctx, party)
}

// prepareInstalledAgentInstallerImage is the installed helper the agent's
// connection enrolls.
func prepareInstalledAgentInstallerImage(ctx context.Context, party setup.AgentParty) (installerIntegrationImage, error) {
	return installedIntegrationImage(ctx, party)
}

// reviewInstalledAgentImage is the installed helper a read of the
// connection reports.
func reviewInstalledAgentImage(ctx context.Context, party setup.AgentParty) (installerIntegrationImage, error) {
	return installedIntegrationImage(ctx, party)
}

func installedIntegrationImage(ctx context.Context, party setup.AgentParty) (installerIntegrationImage, error) {
	image, err := prepareAgentConnectionImage(ctx, party, false)
	if err != nil {
		return nil, err
	}
	installed, ok := image.(installerIntegrationImage)
	if !ok {
		return nil, fmt.Errorf("the installed %s helper %s gives no installer receipt", party, image.Program())
	}
	return installed, nil
}
