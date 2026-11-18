package setup

import (
	"context"
	"errors"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// AgentEnrollment reads the agent enrollment a placed helper copy must name
// to count as its integration installed. With none set no copy counts.
var AgentEnrollment releases.EnrolledFunc

// AgentEnrollmentOn reads agent enrollments from the applications service
// that the connection to OpenAbstractions answers; without a connection the
// agent enrollment can't be read.
func AgentEnrollmentOn(machine func() *client.Machine) releases.EnrolledFunc {
	return func(ctx context.Context, application string) (string, bool, error) {
		m := machine()
		if m == nil {
			return "", false, errors.New("the agent enrollment can't be read: OpenAbstractions isn't connected")
		}
		binding, err := m.ResolveService(ctx, "abstraction.facade/applications@3", client.Requirements{Scope: client.ScopeLocal})
		if err != nil {
			return "", false, err
		}
		result, err := applications.NewApplicationsClient(binding.Transport().WithContext(ctx)).ReadAgentEnrollment(application)
		if err != nil {
			return "", false, err
		}
		if result.Outcome != applications.OutcomePage || result.Enrollment == nil {
			return "", false, nil
		}
		return result.Enrollment.Program, result.Enrollment.State == applications.AgentEnrollmentStateEnrolled, nil
	}
}
