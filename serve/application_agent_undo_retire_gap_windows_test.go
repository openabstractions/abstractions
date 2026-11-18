package main

import (
	"os"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// An Undo that stopped between its two renames and then loses its native
// action is retired only after its program holds its old image again; the
// image moved aside goes back to the program name.
func TestUndoRetiredMidReplacementPutsTheImageBack(t *testing.T) {
	run, program, _, childOld, undo := undoStoppedMidReplacement(t)
	later := time.Now().Add(undoProvenAgeExceeded)
	run.d.now = func() time.Time { return later }
	run.d.agentImages.forget()
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, undo); got.Reason != "source_changed" {
		t.Fatalf("Undo commit: %+v", got)
	}
	checkHolds(t, program, string(childOld))
	if !run.d.lock(run.ctx) {
		t.Fatal("lock")
	}
	defer run.d.unlock()
	if err := run.d.withRegistrationReadLocked(run.ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
		if index := agentUpdateIndex(marks); index[undo] != nil {
			t.Fatal("the Undo was kept")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// undoStoppedMidReplacement is an Undo stopped between its two renames: its
// program name is empty and the image it replaces lies at backup.
func undoStoppedMidReplacement(t *testing.T) (*selfRegisteredRun, string, string, []byte, string) {
	t.Helper()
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
	program := updatedProgram(request.Members[0])
	childOld, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	backup := child.StagedImages[0].Program + ".previous"
	if err := os.Rename(program, backup); err != nil {
		t.Fatal(err)
	}
	return run, program, backup, childOld, child.Intent
}

// An Undo whose moved-aside image cannot be read when it loses its native
// action stays; once the image reads again it goes back and the Undo retires.
func TestUndoWithAnUnreadableBackupStays(t *testing.T) {
	run, program, backup, childOld, undo := undoStoppedMidReplacement(t)
	later := time.Now().Add(undoProvenAgeExceeded)
	run.d.now = func() time.Time { return later }
	run.d.agentImages.forget()
	release := holdProgram(t, backup)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, undo)
	release()
	if _, err := os.Stat(backup); err != nil {
		t.Fatalf("the moved-aside image after the first commit: %v (%+v)", err, got)
	}
	if !undoKept(t, run, undo) {
		t.Fatalf("the Undo retired while its moved-aside image could not be read: %+v", got)
	}
	run.d.agentImages.forget()
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, undo); got.Reason != "source_changed" {
		t.Fatalf("Undo commit: %+v", got)
	}
	checkHolds(t, program, string(childOld))
	if undoKept(t, run, undo) {
		t.Fatal("the Undo was kept")
	}
}

func undoKept(t *testing.T, run *selfRegisteredRun, undo string) bool {
	t.Helper()
	if !run.d.lock(run.ctx) {
		t.Fatal("lock")
	}
	defer run.d.unlock()
	kept := false
	if err := run.d.withRegistrationReadLocked(run.ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
		kept = agentUpdateIndex(marks)[undo] != nil
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return kept
}

// undoProvenAgeExceeded is a clock step far past any Undo proof's age.
const undoProvenAgeExceeded = 30 * 24 * time.Hour
