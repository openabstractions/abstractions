package main

import (
	"os"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

)

// An uncommitted Undo whose kept previous image is gone can no longer be
// proven: its commit retires it and answers source_changed, and the update it
// would undo stays committed.
func TestUnprovenUndoIsRetiredAtCommit(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	pins := keepPins(t, run, request)
	intent, _, _ := interruptedMixed(t, run, request, pins)
	run.d.agentImages.forget()
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Reason != "updated" {
		t.Fatalf("commit: %+v", got)
	}
	run.d.agentCompanionProducer.(*agentCompanionFixture).current = true
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, intent); got.Phase == nil || *got.Phase != applications.AgentUpdatePhaseReady {
		t.Fatalf("ready: %+v", got)
	}
	notices, _, err := run.f.a.book.NotificationHistory()
	if err != nil || len(notices) != 1 {
		t.Fatalf("notices %+v (%v)", notices, err)
	}
	if acted, err := run.f.a.book.DecideNotification(notices[0].ID, asks.NotificationAct, "undo", run.f.panel.Program, nil); err != nil || acted.Outcome != askwire.NotificationDecisionOutcomeActed {
		t.Fatal(acted, err)
	}
	child := run.d.prepareAgentUpdate(run.ctx, run.f.panel, applications.AgentUpdateRequest{UndoOf: intent})
	if child.Outcome != applications.OutcomeApplied || len(child.StagedImages) != 1 {
		t.Fatalf("Undo: %+v", child)
	}
	if err := os.Remove(child.StagedImages[0].Program); err != nil {
		t.Fatal(err)
	}
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, child.Intent); got.Reason != "source_changed" {
		t.Fatalf("Undo commit: %+v", got)
	}
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, child.Intent); got.Outcome != applications.OutcomeUnknown {
		t.Fatalf("retired Undo answered %+v", got)
	}
	if !run.d.lock(run.ctx) {
		t.Fatal("lock")
	}
	defer run.d.unlock()
	if err := run.d.withRegistrationReadLocked(run.ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
		index := agentUpdateIndex(marks)
		if parent := index[intent]; parent == nil || !parent.Committed || index[child.Intent] != nil {
			t.Fatalf("parent %+v, Undo kept %t", parent, index[child.Intent] != nil)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
