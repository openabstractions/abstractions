package main

import (
	"context"
	"errors"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// agentEnrollmentClient reads and asks for an agent integration's native
// enrollment in the runtime.
type agentEnrollmentClient interface {
	ReadAgentEnrollment(context.Context, string) (applications.AgentEnrollmentResult, error)
	SetAgentEnrollment(applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error)
}

type contextEnrollmentClient struct {
	read func(context.Context, string) (applications.AgentEnrollmentResult, error)
	set  func(applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error)
}

func (c contextEnrollmentClient) ReadAgentEnrollment(ctx context.Context, name string) (applications.AgentEnrollmentResult, error) {
	return c.read(ctx, name)
}
func (c contextEnrollmentClient) SetAgentEnrollment(r applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
	return c.set(r)
}

// admitAgentImageForConnection holds the enrolled image of the program image
// names and refuses it when the file changed during the review.
func admitAgentImageForConnection(ctx context.Context, image agentImage, party setup.AgentParty) (agentImage, error) {
	admitted, err := setup.HoldEnrolledAgentImageFrom(ctx, panelMachine(), party, image.Program())
	if err != nil {
		return nil, err
	}
	if admitted.FileKey() != image.FileKey() {
		_ = admitted.Close()
		return nil, errors.New("integration image changed during native permission review")
	}
	return admitted, nil
}
