package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"strings"
)

// These are native result facts, not a person's answer. Unknown service text
// is never copied into the page or mistaken for a refusal by the person.
type enrollmentFailure struct{ outcome, reason string }

func (e *enrollmentFailure) Error() string {
	return "The permission request could not be completed."
}
func enrollmentFailureFor(result applications.AgentEnrollmentResult) error {
	outcome := applications.OutcomeUnknown.String()
	switch result.Outcome {
	case applications.OutcomeApplied, applications.OutcomePage, applications.OutcomeUnknown,
		applications.OutcomeConflict, applications.OutcomeUnavailable, applications.OutcomeForbidden, applications.OutcomeInvalid:
		outcome = result.Outcome.String()
	}
	reason := result.Reason
	switch reason {
	case "", "application", "state", "native_identity", "agent_owner", "registration", "unconfirmed", "revision", "question", "person_answer":
	default:
		if other, ok := strings.CutPrefix(reason, "enrollment:"); ok && validApplicationName(other) {
			reason = "other_enrollment"
		} else {
			reason = "unknown"
		}
	}
	return &enrollmentFailure{outcome: outcome, reason: reason}
}

// Only the original live Add waits. Reads never create or renew a question.
// The enrollment is read again after each change the asks operator observes
// (ASK-O18): the person's answer to its question is one, and a read applies
// a recorded answer before it reports the enrollment.
func waitAgentEnrollment(ctx context.Context, pending applications.AgentEnrollment, read func(context.Context) (applications.AgentEnrollmentResult, error)) error {
	observe, err := resolvePanelQuestionChanges(ctx)
	if err != nil {
		return err
	}
	return followQuestionChanges(ctx, observe, func(ctx context.Context) (bool, error) {
		result, err := read(ctx)
		if err != nil {
			return false, err
		}
		if result.Outcome != applications.OutcomePage || result.Enrollment == nil {
			return false, enrollmentFailureFor(result)
		}
		current := result.Enrollment
		if current.Application != pending.Application || current.Program != pending.Program || current.Revision != pending.Revision {
			return false, errors.New("the permission request changed; check again")
		}
		switch current.State {
		case applications.AgentEnrollmentStateEnrolled:
			return true, ctx.Err()
		case applications.AgentEnrollmentStatePending:
			return false, nil
		default:
			return false, errors.New("the permission was not kept; connection preserved")
		}
	})
}

// agentEnrollmentHeld reads an enrollment answer: enrolled on a page whose
// entry is enrolled, lost on a page whose entry is not or for an unknown
// application, and an error for any other answer, which leaves the page as
// it was.
func agentEnrollmentHeld(result applications.AgentEnrollmentResult) (bool, error) {
	switch {
	case result.Outcome == applications.OutcomeUnknown:
		return false, nil
	case result.Outcome == applications.OutcomePage && result.Enrollment != nil:
		return result.Enrollment.State == applications.AgentEnrollmentStateEnrolled, nil
	}
	return false, fmt.Errorf("agent enrollment read answered %v", result.Outcome)
}
