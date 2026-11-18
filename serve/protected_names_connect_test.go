package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// TestConnectOrSetupNamesOnlyTheSharedGateway registers a gateway copy under
// one of our protected names. Another program of the account asks to enroll
// it under that name and is refused, and the name stays unconnected. The
// Panel's Connect then enrolls it.
func TestConnectOrSetupNamesOnlyTheSharedGateway(t *testing.T) {
	run := agent1478Fixture(t)
	const name = "oa-claude-integration"
	if !protectedName(name) {
		t.Fatalf("%s is not a protected name", name)
	}
	agent1478Register(t, run, name, run.f.answerer.Program)

	got := run.d.setAgentEnrollment(run.ctx, run.f.answerer, applications.AgentEnrollmentRequest{Application: name, Enabled: true})
	if got.Outcome != applications.OutcomeForbidden || got.Reason != "operator_program" {
		t.Fatalf("a program of the account named the gateway copy %s: %+v", name, got)
	}
	read := run.d.readAgentEnrollment(run.ctx, run.f.panel, name)
	if read.Enrollment == nil || read.Enrollment.State != applications.AgentEnrollmentStateNone || read.Enrollment.Revision != "" {
		t.Fatalf("the refused call left an enrollment: %+v", read)
	}

	if connected := agent1478Set(t, run, name, "", true); connected.State != applications.AgentEnrollmentStatePending {
		t.Fatalf("the Panel's Connect did not enroll the gateway copy: %+v", connected)
	}
}
