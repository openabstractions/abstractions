package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

func TestApplicationAgentEnrollmentReadOwnAndGrantedOtherDisclosure(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	view := agent1478Set(t, run, "agent", "", true)
	answer(t, run.f, agent1478Question(t, run, "agent").ID, "keep")
	agent1478Wait(t, run, "agent", "enrolled")
	own := run.d.readAgentEnrollment(run.ctx, run.f.answerer, "agent")
	if own.Outcome != applications.OutcomePage || own.Enrollment == nil || !identity.SameSubjectProgram(own.Enrollment.Program, run.f.answerer.Program) || own.Enrollment.State != applications.AgentEnrollmentStateEnrolled || own.Enrollment.Revision != view.Revision {
		t.Fatal(own)
	}
	other := run.f.comfy
	if result := run.d.readAgentEnrollment(run.ctx, other, "agent"); result.Outcome != applications.OutcomeForbidden || result.Enrollment != nil {
		t.Fatal("ungranted other read", result)
	}
	if err := run.f.a.rights.policy.RegisterAction(ActionApplicationRead); err != nil {
		t.Fatal(err)
	}
	if err := run.f.a.rights.policy.Set(other, ActionApplicationRead, "app:agent", true); err != nil {
		t.Fatal(err)
	}
	result := run.d.readAgentEnrollment(run.ctx, other, "agent")
	if result.Outcome != applications.OutcomePage || result.Enrollment == nil || result.Enrollment.Program != "" || result.Enrollment.State != own.Enrollment.State || result.Enrollment.Revision != own.Enrollment.Revision {
		t.Fatal("other disclosure", result)
	}
	if result := run.d.readAgentEnrollment(run.ctx, run.f.panel, "agent"); result.Enrollment == nil || !identity.SameSubjectProgram(result.Enrollment.Program, run.f.answerer.Program) {
		t.Fatal("operator path lost", result)
	}
	if err := run.f.a.rights.policy.Set(other, ActionApplicationRead, "app:agent", false); err != nil {
		t.Fatal(err)
	}
	if result := run.d.readAgentEnrollment(run.ctx, other, "agent"); result.Outcome != applications.OutcomeForbidden || result.Enrollment != nil {
		t.Fatal("revoked other read", result)
	}
	// The shared gateway's native subject receives no authority from its host.
	agent1478Register(t, run, "gateway", run.f.cli.Program)
	if result := run.d.readAgentEnrollment(run.ctx, run.f.cli, "gateway"); result.Enrollment == nil || !identity.SameSubjectProgram(result.Enrollment.Program, run.f.cli.Program) {
		t.Fatal(result)
	}
	if result := run.d.readAgentEnrollment(run.ctx, run.f.cli, "agent"); result.Outcome != applications.OutcomeForbidden || result.Enrollment != nil {
		t.Fatal("gateway exceeded own scope", result)
	}
}

func TestApplicationAgentEnrollmentReadDoesNotAdmitOperatorWrites(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	// A person-grantable manage rule does not put an agent on the native
	// presenter's fixed operator image list.
	if err := run.f.a.rights.policy.Set(run.f.answerer, ActionApplicationManage, "account", true); err != nil {
		t.Fatal(err)
	}
	if err := run.f.a.rights.policy.RegisterAction(ActionApplicationRead); err != nil {
		t.Fatal(err)
	}
	if err := run.f.a.rights.policy.Set(run.f.answerer, ActionApplicationRead, "app:agent", true); err != nil {
		t.Fatal(err)
	}
	if result := run.d.setAgentEnrollment(run.ctx, run.f.answerer, applications.AgentEnrollmentRequest{Application: "agent", Enabled: true}); result.Outcome != applications.OutcomeForbidden {
		t.Fatal(result)
	}
	if result := run.d.prepareAgentUpdate(run.ctx, run.f.answerer, applications.AgentUpdateRequest{}); result.Outcome != applications.OutcomeForbidden {
		t.Fatal(result)
	}
	if result := run.d.findAgentUpdate(run.ctx, run.f.answerer, applications.AgentUpdateRequest{}); result.Outcome != applications.OutcomeForbidden {
		t.Fatal(result)
	}
	if result := run.d.commitAgentUpdate(run.ctx, run.f.answerer, "intent"); result.Outcome != applications.OutcomeForbidden {
		t.Fatal(result)
	}
}

