package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// agentImage is the helper image a connection enrolls.
type agentImage interface {
	Program() string
	FileKey() string
	Check(context.Context) error
	Close() error
}

// heldAgentImage is the helper image a connection enrolls.
type heldAgentImage = agentImage

// agentImageSteps are the Setup operations agentConnectionImage chooses
// between.
type agentImageSteps struct {
	installed func(context.Context) (heldAgentImage, error)
	kept      func(context.Context) (heldAgentImage, error)
}

// prepareAgentConnectionImage picks the helper Connect enrolls for party:
// for a connected agent its kept enrolled helper, and otherwise the helper
// its integration installer placed. Every Connect, on the app page or the
// connection page, enrolls through it. Without an installed helper it fails
// with the path it looked at and picks no other image.
func prepareAgentConnectionImage(ctx context.Context, party setup.AgentParty, connected bool) (heldAgentImage, error) {
	return agentConnectionImage(ctx, connected, agentImageSteps{
		installed: func(ctx context.Context) (heldAgentImage, error) {
			image, err := setup.HoldInstalledAgentImage(ctx, party)
			if err != nil {
				return nil, err
			}
			return image, nil
		},
		kept: func(ctx context.Context) (heldAgentImage, error) {
			return setup.HoldEnrolledAgentImage(ctx, panelMachine(), party)
		},
	})
}

// agentConnectionImage returns, for a connected agent, its kept enrolled
// helper, and otherwise the installed helper or the reason it is missing.
func agentConnectionImage(ctx context.Context, connected bool, steps agentImageSteps) (heldAgentImage, error) {
	// The helper the administrator installed outranks a kept copy: Connect
	// writes the vendor's entry for the image it returns, which repoints an
	// entry that still starts an old per-user copy.
	if installed, ok := installedAgentImage(ctx, steps); ok {
		return installed, nil
	}
	if connected {
		if kept, err := steps.kept(ctx); err == nil {
			return kept, nil
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return steps.installed(ctx)
}

// installedAgentImage holds the helper an integration installer placed, when
// there is one.
func installedAgentImage(ctx context.Context, steps agentImageSteps) (heldAgentImage, bool) {
	if steps.installed == nil {
		return nil, false
	}
	image, err := steps.installed(ctx)
	if err != nil {
		if !errors.Is(err, setup.ErrNoInstalledAgentImage) {
			slog.Warn("installed integration helper unavailable: {cause}", "component", "agent connection", "cause", err)
		}
		return nil, false
	}
	return image, true
}
