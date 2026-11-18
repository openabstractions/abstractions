package main

import (
	"context"
	"errors"
	"log"
	"runtime"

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
	// perUserCopy keeps the per-user helper copies on platforms whose
	// packages place no helper in an admin-owned folder yet; stale, create
	// and review serve only that choice.
	perUserCopy bool
	stale       func(context.Context, heldAgentImage) bool
	create      func(context.Context) (heldAgentImage, error)
	review      func(context.Context) (heldAgentImage, error)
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
		perUserCopy: agentPerUserCopies(runtime.GOOS),
		stale: func(ctx context.Context, image heldAgentImage) bool {
			return setup.AgentImageCurrency(ctx, panelMachine(), party, image.Program(), image.FileKey()) == "update"
		},
		create: func(ctx context.Context) (heldAgentImage, error) {
			return setup.PrepareAgentImage(ctx, party)
		},
		review: func(ctx context.Context) (heldAgentImage, error) {
			return setup.HoldCurrentAgentImageForReview(ctx, party)
		},
	})
}

// agentPerUserCopies reports whether goos keeps per-user helper copies:
// macOS and Linux packages place no helper in an admin-owned folder yet.
func agentPerUserCopies(goos string) bool { return goos != "windows" }

// agentConnectionImage returns, for a connected agent, its kept enrolled
// helper, and otherwise the installed helper or the reason it is missing.
func agentConnectionImage(ctx context.Context, connected bool, steps agentImageSteps) (heldAgentImage, error) {
	if steps.perUserCopy {
		return agentConnectionImagePerUser(ctx, connected, steps)
	}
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
			log.Printf("agent connection: installed integration helper unavailable: %v", err)
		}
		return nil, false
	}
	return image, true
}

// agentConnectionImagePerUser is the choice on platforms with per-user
// helper copies: for a connected agent its kept enrolled helper. Otherwise
// it returns the helper an integration installer placed, and without one
// the kept helper, a new copy of the installed gateway, or the existing
// helper held for review. When the agent is not connected and the kept
// helper differs from the installed gateway, the kept helper is released
// and the review hold replaces it.
func agentConnectionImagePerUser(ctx context.Context, connected bool, steps agentImageSteps) (heldAgentImage, error) {
	kept, err := steps.kept(ctx)
	if err == nil && connected {
		return kept, nil
	}
	if installed, ok := installedAgentImage(ctx, steps); ok {
		if kept != nil {
			if err := kept.Close(); err != nil {
				return nil, errors.Join(err, installed.Close())
			}
		}
		return installed, nil
	}
	if err == nil {
		if !steps.stale(ctx, kept) {
			return kept, nil
		}
		if err := kept.Close(); err != nil {
			return nil, err
		}
		return steps.review(ctx)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, setup.ErrAgentNotEnrolled) {
		// The helper file stays; the review hold checks it and replaces it
		// when its bytes differ from the installed gateway.
		review, reviewErr := steps.review(ctx)
		if reviewErr != nil {
			return nil, reviewErr
		}
		return review, nil
	}
	created, createErr := steps.create(ctx)
	if createErr == nil {
		return created, nil
	}
	review, reviewErr := steps.review(ctx)
	if reviewErr == nil {
		return review, nil
	}
	return nil, errors.Join(err, createErr, reviewErr)
}
