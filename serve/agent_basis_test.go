package main

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

	asks "github.com/openabstractions/abstraction-asks/go"
)

var agentBasisRevision = strings.Repeat("ab", 24)

func enrolledQuestionMark(basis string) selfMark {
	return selfMark{Kind: "agent", Program: appProgram("agent"), ProgramKey: "key", RegistrationRevision: agentBasisRevision, Question: "q1",
		Agent: &applicationAgentMark{Account: "acct", Binding: strings.Repeat("cd", 32), State: "enrolled", AnsweredBy: asks.AnsweredByOperator, AnsweredMs: 1, Basis: basis}}
}

// A mark with no basis reads as a person's answered question, as marks
// written before the basis existed do. A basis this runtime does not know
// is refused, and never reads as a question.
func TestUnknownBasisIsRefused(t *testing.T) {
	old := enrolledQuestionMark("")
	if old.Agent.basis() != agentBasisQuestion || !old.validAgent() {
		t.Fatal("a mark without a basis no longer reads as a question")
	}
	if named := enrolledQuestionMark(agentBasisQuestion); !named.validAgent() {
		t.Fatal("a question mark is refused")
	}
	if unknown := enrolledQuestionMark("later"); unknown.validAgent() {
		t.Fatal("a mark with an unknown basis is accepted")
	}
	d := &applicationDirectory{}
	if ok, _ := d.agentEvidence(enrolledQuestionMark("later")); ok {
		t.Fatal("an unknown basis has evidence")
	}
}

// Turn on's own enrollment is enrolled at once with the turn_on basis, the
// Panel program recorded and no question asked. Its evidence holds while
// that program is the Panel.
func TestTurnOnEnrollsWithItsOwnBasis(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil })
	if got.Outcome != applications.OutcomeApplied || got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("turn on enrollment: %+v", got)
	}
	run.d.mu.Lock()
	m := run.d.unconfirmed["agent"]
	run.d.mu.Unlock()
	if m.Agent.basis() != agentBasisTurnOn || m.Question != "" || m.Agent.TurnedOnBy != run.f.panel.Program || !m.validAgent() {
		t.Fatalf("the mark: %+v %+v", m, m.Agent)
	}
	if ok, err := run.d.agentEvidence(m); !ok || err != nil {
		t.Fatalf("the evidence of the Panel's Turn on: %v %v", ok, err)
	}
	if pending := run.f.a.book.List(true); len(pending) != 0 {
		t.Fatalf("Turn on asked %d questions", len(pending))
	}
}

// A program other than the Panel that reaches the enrollment write with a
// Turn on context leaves no turn_on mark.
func TestConnectFromAnotherProgramLeavesNoMark(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	_ = run.d.enrollByTurnOn(run.ctx, run.f.answerer, "agent", "", placeTurnOn{}, func() error { return nil })
	run.d.mu.Lock()
	m := run.d.unconfirmed["agent"]
	run.d.mu.Unlock()
	if m.Agent != nil && (m.Agent.basis() == agentBasisTurnOn || m.Agent.State == "enrolled") {
		t.Fatalf("another program's call left an enrollment: %+v", m.Agent)
	}
}

// A turn_on mark stays valid after the Panel is updated or moved: the Panel
// was proven when the mark was written.
func TestTurnOnSurvivesAPanelUpdate(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	if got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil }); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn on: %+v", got)
	}
	run.d.operator = func(string) bool { return false }
	run.d.mu.Lock()
	m := run.d.unconfirmed["agent"]
	run.d.mu.Unlock()
	if ok, err := run.d.agentEvidence(m); !ok || err != nil {
		t.Fatalf("the Turn on after the Panel moved: %v %v", ok, err)
	}
}

// A Keep from an earlier release, a mark with no basis, keeps its basis
// through the enrollment record admission reads, and so does a turn_on mark.
func TestOldQuestionMarkStillAdmits(t *testing.T) {
	old := enrolledQuestionMark("")
	e := registrationEnrollmentsOf(map[string]selfMark{"agent": old})["agent"]
	if back := e.mark(); back.Agent.basis() != agentBasisQuestion || !back.validAgent() {
		t.Fatalf("a Keep from an earlier release: %+v", back.Agent)
	}
	turned := selfMark{Kind: "agent", Program: appProgram("agent"), ProgramKey: "key", RegistrationRevision: agentBasisRevision,
		Agent: &applicationAgentMark{Account: "acct", Binding: strings.Repeat("cd", 32), State: "enrolled", AnsweredMs: 1, Basis: agentBasisTurnOn, TurnedOnBy: appProgram("panel"), TurnedOnRevision: agentBasisRevision}}
	e = registrationEnrollmentsOf(map[string]selfMark{"agent": turned})["agent"]
	if back := e.mark(); back.Agent.basis() != agentBasisTurnOn || back.Agent.TurnedOnBy == "" || !back.validAgent() {
		t.Fatalf("a Turn on through the enrollment record: %+v", back.Agent)
	}
}

// A turn_on mark rests on the registration revision it turned on. A mark
// whose revision moved on, as a changed manifest moves it, has no evidence.
func TestTurnOnRefusedAfterTheRevisionMoves(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	if got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", "", placeTurnOn{}, func() error { return nil }); got.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn on: %+v", got)
	}
	run.d.mu.Lock()
	m := run.d.unconfirmed["agent"]
	run.d.mu.Unlock()
	if m.Agent.TurnedOnRevision != m.RegistrationRevision {
		t.Fatalf("the mark records revision %q and turned on %q", m.RegistrationRevision, m.Agent.TurnedOnRevision)
	}
	moved := m
	agent := *m.Agent
	moved.Agent = &agent
	moved.RegistrationRevision = strings.Repeat("ef", 24)
	if ok, _ := run.d.agentEvidence(moved); ok {
		t.Fatal("a Turn on of an earlier revision still has evidence")
	}
	e := registrationEnrollmentsOf(map[string]selfMark{"agent": moved})["agent"]
	if ok, _ := run.d.agentEvidence(e.mark()); ok {
		t.Fatal("the enrollment record admission reads kept a Turn on of an earlier revision")
	}
}

// Turn on of an app whose enrollment question waits closes that question:
// no question stays pending.
func TestTurnOnClosesTheWaitingQuestion(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, "agent", run.f.answerer.Program)
	pending := agent1478Set(t, run, "agent", "", true)
	q := agent1478Question(t, run, "agent")
	if !q.Pending() {
		t.Fatal("the enrollment question is not pending")
	}
	got := run.d.enrollByTurnOn(run.ctx, run.f.panel, "agent", pending.Revision, placeTurnOn{}, func() error { return nil })
	if got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("Turn on over a waiting question: %+v", got)
	}
	if open := run.f.a.book.List(true); len(open) != 0 {
		t.Fatalf("%d questions stay pending after Turn on", len(open))
	}
}
