package main

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// pinKeeper holds one image pin per program and moves it as the rights
// policy's MoveProgramImage does: a pin at the staged image stays, a pin at
// the old image moves to the staged one, any other pin refuses.
type pinKeeper struct {
	mu   sync.Mutex
	pins map[string]string
}

func keepPins(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) *pinKeeper {
	t.Helper()
	k := &pinKeeper{pins: map[string]string{}}
	for _, m := range request.Members {
		program := updatedProgram(m)
		k.pins[program], _ = imagePin(t, program)
	}
	k.attach(run)
	return k
}

// attach makes run's directory move and read pins through k.
func (k *pinKeeper) attach(run *selfRegisteredRun) {
	run.d.moveProgramImage = k.move
	run.d.programImagePin = func(_ context.Context, s rights.Subject) string { return k.pin(s.Program) }
}

func (k *pinKeeper) move(_ context.Context, s rights.Subject, old, staged string) (bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	pin, ok := k.pins[s.Program]
	switch {
	case !ok || pin == staged:
		return true, nil
	case pin != old:
		return false, nil
	}
	k.pins[s.Program] = staged
	return true, nil
}

func (k *pinKeeper) pin(program string) string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.pins[program]
}

func updatedProgram(m applications.AgentUpdateMember) string {
	return m.StagedProgram[:len(m.StagedProgram)-len(".staged")]
}

// checkFinished checks that m is enrolled at the image its program runs and
// that its pin names that image.
func checkFinished(t *testing.T, run *selfRegisteredRun, pins *pinKeeper, m applications.AgentUpdateMember) {
	t.Helper()
	program := updatedProgram(m)
	now, err := updateImage(run.ctx, program)
	mark := run.d.unconfirmed[m.Application]
	if err != nil || mark.ProgramKey != now.Key || mark.Agent == nil || mark.Agent.State != "enrolled" {
		t.Fatalf("%s enrollment %+v at %+v (%v)", m.Application, mark, now, err)
	}
	if got := pins.pin(program); got != now.Hash {
		t.Fatalf("%s pin %s, runs %s", m.Application, got, now.Hash)
	}
}

// checkUnchanged checks that m's enrollment and pin are as before.
func checkUnchanged(t *testing.T, run *selfRegisteredRun, pins *pinKeeper, m applications.AgentUpdateMember, before selfMark, pin string) {
	t.Helper()
	mark := run.d.unconfirmed[m.Application]
	if mark.ProgramKey != before.ProgramKey || mark.RegistrationRevision != before.RegistrationRevision || mark.Agent == nil || mark.Agent.State != "enrolled" || mark.Agent.UpdateReservation != "" || mark.Agent.Update != nil {
		t.Fatalf("%s changed: before %+v after %+v", m.Application, before, mark)
	}
	if got := pins.pin(updatedProgram(m)); got != pin {
		t.Fatalf("%s pin moved from %s to %s", m.Application, pin, got)
	}
}

// answeredUpdate prepares and answers an update of request's members.
func answeredUpdate(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) applications.AgentUpdateResult {
	t.Helper()
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if pending.Outcome != applications.OutcomeApplied || pending.Question == "" {
		t.Fatalf("prepare: %+v", pending)
	}
	answer(t, run.f, pending.Question, "update")
	return pending
}

// An update whose members all run their staged images when 0.9.1 replaced
// the source finishes, for a person's Update and for a kept connection's
// maintenance, and every pin moves to the staged image.
func TestInterruptedUpdateAllStagedFinishesAfterSourceReplaced(t *testing.T) {
	t.Run("person", func(t *testing.T) {
		run, request := agentUpdateFixture(t)
		pins := keepPins(t, run, request)
		pending := answeredUpdate(t, run, request)
		publishAgentUpdateFixture(t, request)
		replaceUpdateSource(t, run, request)
		if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "updated" || len(got.Enrollments) != 2 {
			t.Fatalf("commit: %+v", got)
		}
		for _, m := range request.Members {
			checkFinished(t, run, pins, m)
		}
	})
	t.Run("maintenance", func(t *testing.T) {
		run, request := agentMaintenanceFixture(t)
		pins := keepPins(t, run, request)
		prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
		if prepared.Outcome != applications.OutcomeApplied || prepared.Question != "" {
			t.Fatalf("prepare: %+v", prepared)
		}
		publishAgentUpdateFixture(t, request)
		replaceUpdateSource(t, run, request)
		if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent); got.Reason != "updated" || len(got.Enrollments) != 2 {
			t.Fatalf("commit: %+v", got)
		}
		for _, m := range request.Members {
			checkFinished(t, run, pins, m)
		}
	})
}

// interruptedMixed leaves an answered update with the first member placed
// and the second at its old image, then replaces the source. It returns the
// intent and the second member's mark and pin before the commit.
func interruptedMixed(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest, pins *pinKeeper) (string, selfMark, string) {
	t.Helper()
	return interruptedPlacing(t, run, request, pins, 0)
}

// interruptedPlacing is interruptedMixed with member placed and the other of
// the two members at its old image.
func interruptedPlacing(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest, pins *pinKeeper, member int) (string, selfMark, string) {
	t.Helper()
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if pending.Question != "" {
		answer(t, run.f, pending.Question, "update")
	}
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("retained update: %+v", got)
	}
	placed := request
	placed.Members = request.Members[member : member+1]
	publishAgentUpdateFixture(t, placed)
	replaceUpdateSource(t, run, request)
	other := request.Members[1-member]
	return pending.Intent, run.d.unconfirmed[other.Application], pins.pin(updatedProgram(other))
}

// freshUpdate prepares, answers, places and commits an update of request's
// members from the source now installed, as the monitor does at its next
// start.
func freshUpdate(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) applications.AgentUpdateResult {
	t.Helper()
	next := request
	next.Members = nil
	for _, m := range request.Members {
		if err := os.WriteFile(m.StagedProgram, []byte("0.9.1 installed gateway"), 0o600); err != nil {
			t.Fatal(err)
		}
		cur := run.d.currentAgentEnrollment(run.ctx, m.Application)
		if cur.Enrollment == nil {
			t.Fatal(m.Application, cur)
		}
		next.Members = append(next.Members, applications.AgentUpdateMember{Application: m.Application, ExpectedRevision: cur.Enrollment.Revision, StagedProgram: m.StagedProgram})
	}
	run.d.agentImages.forget()
	pending := answeredUpdate(t, run, next)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("fresh update: %+v", got)
	}
	publishAgentUpdateFixture(t, next)
	return run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
}

// The placed member finishes and the member still at its old image leaves
// with its enrollment and pin; a fresh update then brings both to the new
// image without update_pending.
func TestInterruptedUpdateMixedFinishesStagedMembersOnly(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	intent, before, pin := interruptedMixed(t, run, request, pins)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent)
	if got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != request.Members[0].Application {
		t.Fatalf("commit: %+v", got)
	}
	checkFinished(t, run, pins, request.Members[0])
	checkUnchanged(t, run, pins, request.Members[1], before, pin)
	if out := os.Getenv("OA_READ_AFTER_SPLIT_MARKS"); out != "" {
		body, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
		if err != nil || os.WriteFile(out, body, 0o600) != nil {
			t.Fatal(err)
		}
	}
	if again := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); again.Reason != "updated" || len(again.Enrollments) != 1 {
		t.Fatalf("commit replay: %+v", again)
	}
	if got := freshUpdate(t, run, request); got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("fresh commit: %+v", got)
	}
	for _, m := range request.Members {
		checkFinished(t, run, pins, m)
	}
}

// A member at an image neither old nor staged leaves and gains nothing.
func TestInterruptedUpdateThirdImageGainsNothing(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := answeredUpdate(t, run, request)
	placed := request
	placed.Members = request.Members[:1]
	publishAgentUpdateFixture(t, placed)
	third := request.Members[1]
	before, pin := run.d.unconfirmed[third.Application], pins.pin(updatedProgram(third))
	if err := os.WriteFile(updatedProgram(third), []byte("a third image"), 0o600); err != nil {
		t.Fatal(err)
	}
	replaceUpdateSource(t, run, request)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != request.Members[0].Application {
		t.Fatalf("commit: %+v", got)
	}
	checkUnchanged(t, run, pins, third, before, pin)
}

// Without the person's Update nothing finishes under a replaced source.
func TestInterruptedUpdateWithoutAnswerFinishesNothing(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if pending.Question == "" {
		t.Fatalf("prepare: %+v", pending)
	}
	before := map[string]selfMark{}
	pinned := map[string]string{}
	for _, m := range request.Members {
		before[m.Application], pinned[m.Application] = run.d.unconfirmed[m.Application], pins.pin(updatedProgram(m))
	}
	placed := request
	placed.Members = request.Members[:1]
	publishAgentUpdateFixture(t, placed)
	replaceUpdateSource(t, run, request)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason == "updated" || len(got.Enrollments) != 0 {
		t.Fatalf("commit: %+v", got)
	}
	for _, m := range request.Members {
		mark := run.d.unconfirmed[m.Application]
		if mark.ProgramKey != before[m.Application].ProgramKey || mark.RegistrationRevision != before[m.Application].RegistrationRevision || pins.pin(updatedProgram(m)) != pinned[m.Application] {
			t.Fatalf("%s changed without an answer: %+v", m.Application, mark)
		}
	}
}

// While the source is installed, a partly placed batch waits for every
// member.
func TestSourcePresentBatchStaysAtomic(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := answeredUpdate(t, run, request)
	placed := request
	placed.Members = request.Members[:1]
	publishAgentUpdateFixture(t, placed)
	before, pin := run.d.unconfirmed[request.Members[0].Application], pins.pin(updatedProgram(request.Members[0]))
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" || len(got.Enrollments) != 0 {
		t.Fatalf("partial commit: %+v", got)
	}
	if mark := run.d.unconfirmed[request.Members[0].Application]; mark.ProgramKey != before.ProgramKey || pins.pin(updatedProgram(request.Members[0])) != pin {
		t.Fatalf("placed member moved early: %+v", mark)
	}
	rest := request
	rest.Members = request.Members[1:]
	publishAgentUpdateFixture(t, rest)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("commit: %+v", got)
	}
}

// Undo after a split covers only the finished member: the committed record
// an Undo is prepared from names that member alone, and the Undo brings it
// back to its earlier image under the replaced source.
func TestUndoAfterSplitOffersFinishedMembers(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	pins := keepPins(t, run, request)
	intent, _, _ := interruptedMixed(t, run, request, pins)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "updated" {
		t.Fatalf("commit: %+v", got)
	}
	run.d.agentCompanionProducer.(*agentCompanionFixture).current = true
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Phase == nil || *got.Phase != applications.AgentUpdatePhaseReady {
		t.Fatalf("ready: %+v", got)
	}
	finished := request.Members[0].Application
	record := run.d.unconfirmed[finished].Agent.Update
	if record == nil || record.ID != intent || len(record.Members) != 1 || record.Members[0].Application != finished || len(record.Request.Members) != 1 {
		t.Fatalf("undo record: %+v", record)
	}
	if other := run.d.unconfirmed[request.Members[1].Application].Agent; other.Update != nil || other.UpdateReservation != "" {
		t.Fatalf("released member still in the update: %+v", other)
	}
	notices, _, err := run.f.a.book.NotificationHistory()
	if err != nil || len(notices) != 1 {
		t.Fatalf("notices %+v (%v)", notices, err)
	}
	if acted, err := run.f.a.book.DecideNotification(notices[0].ID, asks.NotificationAct, "undo", run.f.panel.Program, nil); err != nil || acted.Outcome != askwire.NotificationDecisionOutcomeActed {
		t.Fatal(acted, err)
	}
	child := run.d.prepareAgentUpdate(run.ctx, run.f.panel, applications.AgentUpdateRequest{UndoOf: intent})
	if child.Outcome != applications.OutcomeApplied || child.Reason != "update_ready" || len(child.StagedImages) != 1 || child.StagedImages[0].Application != finished {
		t.Fatalf("Undo after the split: %+v", child)
	}
	program := updatedProgram(request.Members[0])
	stage := child.StagedImages[0].Program
	if err := os.Rename(program, stage+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, program); err != nil {
		t.Fatal(err)
	}
	restored := run.d.commitAgentUpdate(run.ctx, run.f.panel, child.Intent)
	if restored.Outcome != applications.OutcomeApplied || restored.Phase == nil || *restored.Phase != applications.AgentUpdatePhaseReady || len(restored.Enrollments) != 1 {
		t.Fatalf("Undo commit: %+v", restored)
	}
	if body, err := os.ReadFile(program); err != nil || string(body) != "old "+finished {
		t.Fatalf("%s runs %q after Undo (%v)", finished, body, err)
	}
	checkFinished(t, run, pins, request.Members[0])
}

// A stop after the split and before the fresh prepare loses nothing: after a
// restart the fresh update brings both members to the new image.
func TestStopBeforeFreshPrepareLosesNothing(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	intent, before, pin := interruptedMixed(t, run, request, pins)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "updated" {
		t.Fatalf("commit: %+v", got)
	}
	excluded := run.d.agentExcluded
	run.start(t)
	agent1478Attach(t, run)
	run.d.agentCompanionProducer = &agentCompanionFixture{}
	run.d.agentExcluded = excluded
	pins.attach(run)
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	checkFinished(t, run, pins, request.Members[0])
	checkUnchanged(t, run, pins, request.Members[1], before, pin)
	if got := freshUpdate(t, run, request); got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("fresh commit after restart: %+v", got)
	}
	for _, m := range request.Members {
		checkFinished(t, run, pins, m)
	}
}

// A pin naming neither the old nor the staged image takes its member out of
// the update; the others finish, nothing waits at update_pending, and the
// refused member's enrollment no longer reads as enrolled.
func TestRefusedPinNeverHoldsAnUpdate(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	foreign := request.Members[1]
	pins.pins[updatedProgram(foreign)] = "0000000000000000000000000000000000000000000000000000000000000000"
	before := run.d.unconfirmed[foreign.Application]
	pending := answeredUpdate(t, run, request)
	publishAgentUpdateFixture(t, request)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != request.Members[0].Application {
		t.Fatalf("commit: %+v", got)
	}
	checkFinished(t, run, pins, request.Members[0])
	mark := run.d.unconfirmed[foreign.Application]
	if mark.ProgramKey != before.ProgramKey || mark.Agent == nil || mark.Agent.UpdateReservation != "" || mark.Agent.Update != nil {
		t.Fatalf("refused member: before %+v after %+v", before, mark)
	}
	// The monitor reads this enrollment as not enrolled and leaves the member
	// out of its next batch (TestAgentConnectionBatchLeavesOutARefusedMember).
	if got := run.d.currentAgentEnrollment(run.ctx, foreign.Application); got.Enrollment == nil || got.Enrollment.State == applications.AgentEnrollmentStateEnrolled {
		t.Fatalf("refused member reads as enrolled: %+v", got)
	}
}

// A commit that the enrollment check refuses moves no pin.
func TestRefusedCommitMovesNoPin(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := answeredUpdate(t, run, request)
	publishAgentUpdateFixture(t, request)
	member := request.Members[0]
	staged, err := updateImage(run.ctx, updatedProgram(member))
	if err != nil {
		t.Fatal(err)
	}
	run.d.mu.Lock()
	err = run.d.withRegistrationStorageLocked(run.ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
		if err != nil {
			return err
		}
		next := maps.Clone(marks)
		intruder := marks[member.Application]
		agent := *intruder.Agent
		agent.Update, agent.UpdateReservation = nil, ""
		intruder.Agent, intruder.ProgramKey = &agent, staged.Key
		next["batch-intruder"] = intruder
		run.d.selfBase = base
		return run.d.persistAgentUpdate(run.ctx, next, legacy, nil)
	})
	run.d.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	before := map[string]string{}
	for _, m := range request.Members {
		before[m.Application] = pins.pin(updatedProgram(m))
	}
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason == "updated" {
		t.Fatalf("commit beside an enrolled subject at the staged image: %+v", got)
	}
	for _, m := range request.Members {
		if got := pins.pin(updatedProgram(m)); got != before[m.Application] {
			t.Fatalf("%s pin moved from %s to %s by a refused commit", m.Application, before[m.Application], got)
		}
	}
}

// The member that holds the update record is the one released: the record
// moves to the finished member, a replayed commit reads it there, and a fresh
// update brings both forward.
func TestReleasedRecordHolderMovesTheRecord(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	holder, finished := request.Members[0], request.Members[1]
	intent, before, pin := interruptedPlacing(t, run, request, pins, 1)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != finished.Application {
		t.Fatalf("commit: %+v", got)
	}
	checkFinished(t, run, pins, finished)
	checkUnchanged(t, run, pins, holder, before, pin)
	if record := run.d.unconfirmed[finished.Application].Agent.Update; record == nil || record.ID != intent || !record.Committed {
		t.Fatalf("record at the finished member: %+v", record)
	}
	if again := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); again.Reason != "updated" || len(again.Enrollments) != 1 {
		t.Fatalf("commit replay: %+v", again)
	}
	if got := freshUpdate(t, run, request); got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("fresh commit: %+v", got)
	}
	for _, m := range request.Members {
		checkFinished(t, run, pins, m)
	}
}

// A stop after a pin moved and before the record was saved loses nothing:
// after a restart the commit moves the remaining pin and finishes.
func TestStopBetweenPinMoveAndSave(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	pending := answeredUpdate(t, run, request)
	publishAgentUpdateFixture(t, request)
	var moved []string
	run.d.moveProgramImage = func(ctx context.Context, s rights.Subject, old, staged string) (bool, error) {
		if len(moved) == 1 {
			return false, context.Canceled
		}
		moved = append(moved, s.Program)
		return pins.move(ctx, s, old, staged)
	}
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_pending" || len(moved) != 1 {
		t.Fatalf("commit stopped after the first pin: %+v (moved %v)", got, moved)
	}
	if now, _ := imagePin(t, moved[0]); pins.pin(moved[0]) != now {
		t.Fatal("the first pin did not move before the stop")
	}
	for _, m := range request.Members {
		if mark := run.d.unconfirmed[m.Application]; mark.Agent == nil || mark.Agent.MovedKey != "" {
			t.Fatalf("%s enrolled at the staged image before the save: %+v", m.Application, mark.Agent)
		}
	}
	excluded := run.d.agentExcluded
	run.start(t)
	agent1478Attach(t, run)
	run.d.agentCompanionProducer = &agentCompanionFixture{}
	run.d.agentExcluded = excluded
	pins.attach(run)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("commit after restart: %+v", got)
	}
	for _, m := range request.Members {
		checkFinished(t, run, pins, m)
	}
}

// After a refused pin a fresh update of the finished member commits without
// update_pending; the member whose pin names a third image stays unchanged.
func TestFreshUpdateAfterARefusedPin(t *testing.T) {
	run, request := agentUpdateFixture(t)
	pins := keepPins(t, run, request)
	foreign := request.Members[1]
	third := "0000000000000000000000000000000000000000000000000000000000000000"
	pins.pins[updatedProgram(foreign)] = third
	pending := answeredUpdate(t, run, request)
	publishAgentUpdateFixture(t, request)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "updated" || len(got.Enrollments) != 1 {
		t.Fatalf("commit: %+v", got)
	}
	before := run.d.unconfirmed[foreign.Application]
	finished := request
	finished.Members = request.Members[:1]
	replaceUpdateSource(t, run, request)
	got := freshUpdate(t, run, finished)
	if got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != request.Members[0].Application {
		t.Fatalf("fresh commit: %+v", got)
	}
	checkFinished(t, run, pins, request.Members[0])
	checkUnchanged(t, run, pins, foreign, before, third)
}
