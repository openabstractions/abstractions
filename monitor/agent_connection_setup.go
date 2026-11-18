package main

import (
	"context"
	"errors"
	"fmt"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// errAgentNameHeld is an agent's name that another program still holds after
// the installed helper registered for it.
var errAgentNameHeld = errors.New("native assistant registration names a different image")

// agentConnectionSetup owns native enrollment for Claude, Codex and OpenCode.
// Each consumer supplies its captured image and presentation of service errors;
// Applications alone creates the person's agent Keep receipt.
func agentConnectionSetup(ctx context.Context, image claudePanelImage, client claudeEnrollmentClient, register func(context.Context, fwire.ApplicationDescriptor) (fwire.ApplicationChange, error), base, title string, await bool, failure func(applications.AgentEnrollmentResult) error) (string, error) {
	application := agentImageApplication(image, base)
	if err := image.Check(ctx); err != nil {
		return "unknown", err
	}
	observed, err := client.ReadAgentEnrollment(ctx, application)
	if err != nil {
		return "unknown", err
	}
	observeAgentEnrollment(ctx, "first_read", map[string]string{"application": application, "outcome": observed.Outcome.String()})
	if observed.Outcome == applications.OutcomeUnknown {
		changed, err := register(ctx, fwire.ApplicationDescriptor{Name: application, Program: image.Program(), Title: title})
		if err != nil {
			return "unknown", err
		}
		if changed.Outcome != fwire.ApplicationOutcomeApplied {
			return "unknown", fmt.Errorf("native assistant registration refused (%s: %s)", changed.Outcome, changed.Reason)
		}
		if err := image.Check(ctx); err != nil {
			return "unknown", err
		}
		observed, err = client.ReadAgentEnrollment(ctx, application)
		if err != nil {
			return "unknown", err
		}
	}
	if observed.Outcome != applications.OutcomePage || observed.Enrollment == nil {
		return "unknown", errors.New("native assistant registration could not be confirmed")
	}
	entry := observed.Enrollment
	if !agentEnrollmentMatchesImage(ctx, entry.Program, image) {
		// The name is held by an earlier helper. The installed helper
		// registers for it, and the service decides whether it takes over.
		held := entry.Program
		changed, err := register(ctx, fwire.ApplicationDescriptor{Name: application, Program: image.Program(), Title: title})
		if err != nil {
			return "unknown", err
		}
		if observed, err = client.ReadAgentEnrollment(ctx, application); err != nil {
			return "unknown", err
		}
		if observed.Outcome != applications.OutcomePage || observed.Enrollment == nil || !agentEnrollmentMatchesImage(ctx, observed.Enrollment.Program, image) {
			return "unknown", fmt.Errorf("%w: %s is registered to %s (%s: %s)", errAgentNameHeld, application, held, changed.Outcome, changed.Reason)
		}
		entry = observed.Enrollment
		if err := image.Check(ctx); err != nil {
			return "unknown", err
		}
	}
	observeAgentEnrollment(ctx, "read", map[string]string{"program": entry.Program, "state": entry.State.String()})
	if entry.State == applications.AgentEnrollmentStateEnrolled {
		return "enrolled", nil
	}
	request := applications.AgentEnrollmentRequest{Application: application, ExpectedRevision: entry.Revision, Enabled: true}
	if application == integrations.HelperOf(product.InstalledAgentConnectionParty()) {
		bind := true
		request.BindCatalogueHost = &bind
	}
	observeAgentEnrollment(ctx, "request_sent", map[string]string{"revision": entry.Revision, "state": entry.State.String()})
	requested, err := client.SetAgentEnrollment(request)
	if err != nil {
		return "unknown", err
	}
	answer := map[string]string{"outcome": requested.Outcome.String(), "reason": requested.Reason}
	if requested.Enrollment != nil {
		answer["state"] = requested.Enrollment.State.String()
	}
	observeAgentEnrollment(ctx, "answer", answer)
	if requested.Outcome != applications.OutcomeApplied || requested.Enrollment == nil {
		if failure != nil {
			return "unknown", failure(requested)
		}
		return "unknown", fmt.Errorf("native assistant Keep request refused (%s: %s)", requested.Outcome, requested.Reason)
	}
	switch requested.Enrollment.State {
	case applications.AgentEnrollmentStatePending:
		if await {
			observeAgentEnrollment(ctx, "waiting", map[string]string{"application": application})
			err := waitClaudeEnrollment(ctx, image, client, *requested.Enrollment)
			waited := map[string]string{"application": application}
			if err != nil {
				waited["error"] = err.Error()
			}
			observeAgentEnrollment(ctx, "waited", waited)
			if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
				return "pending", nil
			}
			if err != nil {
				return "unknown", err
			}
			return "enrolled", nil
		}
		return "pending", nil
	case applications.AgentEnrollmentStateEnrolled:
		return "enrolled", nil
	default:
		return "none", errors.New("native assistant Keep has not been requested")
	}
}

func agentEnrollmentMatchesImage(ctx context.Context, program string, image claudePanelImage) bool {
	registered, err := fileid.Resolve(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks})
	return err == nil && registered.Key() == image.FileKey()
}

// The enrollment wait ends when the person answers the Keep question, the
// question ends, or the caller ends the Connect.
func waitClaudeEnrollment(ctx context.Context, image claudePanelImage, client claudeEnrollmentClient, pending applications.AgentEnrollment) error {
	return waitCodexEnrollment(ctx, pending, func(poll context.Context) (applications.AgentEnrollmentResult, error) {
		if err := image.Check(poll); err != nil {
			return applications.AgentEnrollmentResult{}, err
		}
		return client.ReadAgentEnrollment(poll, pending.Application)
	})
}
