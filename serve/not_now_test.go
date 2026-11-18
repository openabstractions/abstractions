package main

import (
	"context"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// notNowProgram registers a pending program, asks its one question and
// answers Not now.
func notNowProgram(t *testing.T) (*selfRegisteredRun, string, string) {
	t.Helper()
	run := newSelfRegisteredRun(t)
	candidate := pendingProgramRegistration(t, run, "provider", registration.SourceSelfRegistration)
	q := programKeepQuestion(t, run, candidate.Key)
	answer(t, run.f, q.ID, "not_now")
	waitUnfollowed(t, run.k, q.ID)
	return run, candidate.Key, q.ID
}

// pendingQuestionCount is the number of questions the book holds pending.
func pendingQuestionCount(run *selfRegisteredRun) int {
	return len(run.f.a.book.List(true))
}

// After Not now a new registration of the same app, and a restart, raise
// nothing; the row waits for Turn on.
func TestRegistrationAfterNotNowAsksNothing(t *testing.T) {
	run, key, question := notNowProgram(t)
	_, image, _, ok := run.d.programSelfEntry(key)
	if !ok {
		t.Fatal("the Not now program is no longer pending")
	}
	candidate, _ := programRegistrationNow(run.d, key)
	again := run.d.publishProgramRegistration(run.ctx, candidate.Revision, false, candidate, &image, "operator")
	if again.Outcome == registration.OutcomeUnavailable {
		t.Fatalf("registering again: %+v", again)
	}
	if n := pendingQuestionCount(run); n != 0 {
		t.Fatalf("a registration after Not now raised %d questions", n)
	}
	if _, _, mark, ok := run.d.programSelfEntry(key); !ok || mark.Question != question {
		t.Fatalf("the registration no longer names the Not now answer: %+v %v", mark, ok)
	}
	run.k.resume()
	if n := pendingQuestionCount(run); n != 0 {
		t.Fatalf("a resume after Not now raised %d questions", n)
	}
	// The app changes its own manifest: a new revision, and still no
	// question.
	current, _ := programRegistrationNow(run.d, key)
	current.ProductName = "Changed provider"
	changed := run.d.publishProgramRegistration(run.ctx, current.Revision, false, current, &image, "operator")
	if changed.Outcome != registration.OutcomeApplied || changed.Revision == current.Revision {
		t.Fatalf("the changed manifest: %+v", changed)
	}
	if n := pendingQuestionCount(run); n != 0 {
		t.Fatalf("a changed manifest after Not now raised %d questions", n)
	}
	if err := run.d.askKeep(selfRegisteredProgramName(key)); err != nil {
		t.Fatal(err)
	}
	if n := pendingQuestionCount(run); n != 0 {
		t.Fatalf("asking about the changed registration after Not now raised %d questions", n)
	}
	// Another app's program still gets its own question.
	other := registry3Candidate(t, "other")
	other.Key, other.Spec.Program = run.f.answerer.Program, run.f.answerer.Program
	other.ProductName = "Other provider"
	other.Source, other.State = registration.SourceSelfRegistration, registration.StatePendingApproval
	_, captured := registration1459File(t, "other", other.Spec.Program, other.ProductName)
	captured.Source.FileKey = identity.ProgramKey(other.Spec.Program)
	if out := run.d.publishProgramRegistration(run.ctx, "", true, other, &captured.Source, "operator"); out.Outcome != registration.OutcomeApplied {
		t.Fatalf("the other app: %+v", out)
	}
	if q := programKeepQuestion(t, run, other.Key); q.ID == question {
		t.Fatal("the other app reused the Not now question")
	}
}

// After Not now a feature call of the app's program takes the first-use
// path for that one permission: one question for the one use, named by the
// refusal.
func TestFeatureCallAfterNotNowRaisesItsFirstUseQuestion(t *testing.T) {
	run, _, _ := notNowProgram(t)
	a, subject := typedRuntime(t)
	subject.Program = run.f.comfy.Program
	a.rights.turnedOff = run.d.turnedOffProgram
	selection := typedTestSelection(false)
	operation := rwire.ConcreteResource{Permission: selection.Permission, Target: selection.Selector.Target}
	asked := &inference.Asked{}
	decision := a.rights.decideTypedAsking(inference.WithAsked(context.Background(), asked), subject, operation)
	if decision.Outcome != rwire.BatchCheckOutcomeChecked || decision.Outcomes[0] != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("decision %+v", decision)
	}
	if ids := asked.IDs(); len(ids) != 1 {
		t.Fatalf("the refusal names %d first-use questions", len(ids))
	}
	if causes := asked.Causes(); len(causes) != 0 {
		t.Fatalf("Not now silenced the call: %v", causes)
	}
}
