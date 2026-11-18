package main

import (
	"context"
	"errors"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// heldAgentImage is the helper image a connection enrolls.
type heldAgentImage interface {
	Program() string
	FileKey() string
	Check(context.Context) error
	Close() error
}

// agentImageSteps are the Setup operations agentConnectionImage chooses
// between.
type agentImageSteps struct {
	kept   func(context.Context) (heldAgentImage, error)
	stale  func(context.Context, heldAgentImage) bool
	create func(context.Context) (heldAgentImage, error)
	review func(context.Context) (heldAgentImage, error)
}

// prepareAgentConnectionImage picks the helper Connect enrolls for party
// through Setup.
func prepareAgentConnectionImage(ctx context.Context, party setup.AgentParty, connected bool) (heldAgentImage, error) {
	return agentConnectionImage(ctx, connected, agentImageSteps{
		kept: func(ctx context.Context) (heldAgentImage, error) {
			return setup.HoldEnrolledAgentImage(ctx, panelMachine(), party)
		},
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

// agentConnectionImage returns the kept enrolled helper, a new copy of the
// installed gateway, or the existing helper held for review. When the agent
// is not connected and the kept helper differs from the installed gateway,
// as after a Disconnect that left its enrollment, the kept helper is released
// and the review hold replaces it.
func agentConnectionImage(ctx context.Context, connected bool, steps agentImageSteps) (heldAgentImage, error) {
	kept, err := steps.kept(ctx)
	if err == nil {
		if connected || !steps.stale(ctx, kept) {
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
