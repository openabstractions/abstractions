package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rightspolicy "github.com/openabstractions/abstraction-rights/go"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"golang.org/x/sys/windows"
)

// holdProgram opens program with no sharing, as a virus scanner or an
// indexer does for a moment; the returned function lets it go.
func holdProgram(t *testing.T, program string) func() {
	t.Helper()
	name, err := windows.UTF16PtrFromString(program)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			windows.CloseHandle(h)
		}
	}
	t.Cleanup(release)
	return release
}

// allowReads gives each member's program a lending permission through the
// person's first-use Allow, which pins the image at its path.
func allowReads(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) {
	t.Helper()
	policy := run.f.a.rights.policy
	for _, m := range request.Members {
		snapshot, err := policy.OperatorSnapshot()
		if err != nil {
			t.Fatal(err)
		}
		raw := make([]byte, 16)
		rand.Read(raw)
		id := hex.EncodeToString(raw)
		yes := true
		subject := rights.Subject{Account: run.d.owner, Program: updatedProgram(m)}
		rules := []rights.PolicyRule{{Subject: subject, Action: ActionLend, Resource: "server:ollama", Permit: true}}
		edit, err := policy.ApplyFirstUseAllow(run.ctx, snapshot.Revision, rules, rightspolicy.RuleEdit{Permit: &yes, By: run.f.panel, Exact: true}, id, []string{id}, func() error { return nil })
		if err != nil || edit.Outcome != rights.PolicyEditOutcomeApplied {
			t.Fatal(edit, err)
		}
		if pin, _ := imagePin(t, subject.Program); policy.PinOf(run.ctx, subject).Digest != pin {
			t.Fatalf("%s: the Allow pinned no image", m.Application)
		}
	}
}

// checkKept checks that m is enrolled at the image its program runs, that
// rights pins that image, and that its lending permission still answers.
func checkKept(t *testing.T, run *selfRegisteredRun, m applications.AgentUpdateMember) {
	t.Helper()
	program := updatedProgram(m)
	now, err := updateImage(run.ctx, program)
	mark := run.d.unconfirmed[m.Application]
	if err != nil || mark.ProgramKey != now.Key || mark.Agent == nil || mark.Agent.State != "enrolled" {
		t.Fatalf("%s enrollment %+v at %+v (%v)", m.Application, mark, now, err)
	}
	subject := rights.Subject{Account: run.d.owner, Program: program}
	policy := run.f.a.rights.policy
	if got := policy.PinOf(run.ctx, subject).Digest; got != now.Hash {
		t.Fatalf("%s pin %s, runs %s", m.Application, got, now.Hash)
	}
	if got := policy.Decide(subject, ActionLend, "server:ollama").Outcome; got != rights.DecisionOutcomePermitted {
		t.Fatalf("%s lending permission: %v", m.Application, got)
	}
}

// A program another program holds for a moment while an interrupted update
// finishes makes the update wait; once it is let go the update finishes
// with every connection and permission kept. The real rights policy moves
// the pins.
func TestInterruptedUpdateWaitsForAHeldProgram(t *testing.T) {
	setup := func(t *testing.T) (*selfRegisteredRun, applications.AgentUpdateRequest, string) {
		run, request := agentUpdateFixture(t)
		run.d.connectRules = run.f.a.rights
		allowReads(t, run, request)
		pending := answeredUpdate(t, run, request)
		publishAgentUpdateFixture(t, request)
		replaceUpdateSource(t, run, request)
		return run, request, pending.Intent
	}
	finish := func(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest, intent string) {
		run.d.agentImages.forget()
		if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "updated" || len(got.Enrollments) != len(request.Members) {
			t.Fatalf("commit after the program was let go: %+v", got)
		}
		for _, m := range request.Members {
			checkKept(t, run, m)
		}
	}
	t.Run("held_while_read", func(t *testing.T) {
		run, request, intent := setup(t)
		release := holdProgram(t, updatedProgram(request.Members[0]))
		if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "update_pending" {
			t.Fatalf("commit with a held program: %+v", got)
		}
		release()
		finish(t, run, request, intent)
	})
	t.Run("held_while_pin_moves", func(t *testing.T) {
		run, request, intent := setup(t)
		policy := run.f.a.rights.policy
		held := updatedProgram(request.Members[0])
		holds := 0
		run.d.moveProgramImage = func(ctx context.Context, s rights.Subject, old, staged string) (bool, error) {
			if s.Program == held && holds == 0 {
				holds++
				defer holdProgram(t, held)()
			}
			return policy.MoveProgramImage(ctx, s, old, staged)
		}
		if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "update_pending" || holds != 1 {
			t.Fatalf("commit with a program held while its pin moves: %+v (holds %d)", got, holds)
		}
		finish(t, run, request, intent)
	})
}

// A source program held for a moment splits nothing: the partly placed batch
// waits and stays whole while its source is installed.
func TestHeldSourceKeepsTheBatchWhole(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := answeredUpdate(t, run, request)
	placed := request
	placed.Members = request.Members[:1]
	publishAgentUpdateFixture(t, placed)
	second := request.Members[1]
	before, pin := run.d.unconfirmed[second.Application], pins.pin(updatedProgram(second))
	release := holdProgram(t, request.SourceProgram)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_pending" || len(got.Enrollments) != 0 {
		t.Fatalf("commit with a held source: %+v", got)
	}
	release()
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" || len(got.Enrollments) != 0 {
		t.Fatalf("commit once the source is let go: %+v", got)
	}
	if mark := run.d.unconfirmed[second.Application]; mark.Agent == nil || mark.Agent.UpdateReservation == "" && mark.Agent.Update == nil || pins.pin(updatedProgram(second)) != pin || mark.ProgramKey != before.ProgramKey {
		t.Fatalf("%s left the batch: %+v", second.Application, mark)
	}
}
