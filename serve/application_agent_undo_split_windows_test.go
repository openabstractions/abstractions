package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	askwire "github.com/openabstractions/abstraction-asks/go/abstraction/asks/api"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// An Undo after a split holds updates back from the source installed at the
// Undo: the next prepare from that source answers not_now with the Undo, and
// a newer source is offered.
func TestUndoAfterSplitHoldsBackTheInstalledSource(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	read := run.d.agentImage
	run.d.agentImage = func(ctx context.Context, program, binding string) (applicationAgentImage, error) {
		image, err := read(ctx, program, binding)
		if err == nil && image.Release != nil {
			if payload, _ := os.ReadFile(program); strings.HasPrefix(string(payload), "fourth") {
				image.Release.Release[3] = 4
			}
		}
		return image, err
	}
	pins := keepPins(t, run, request)
	intent, _, _ := interruptedMixed(t, run, request, pins)
	if err := os.WriteFile(request.SourceProgram, []byte("third installed gateway"), 0o600); err != nil {
		t.Fatal(err)
	}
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
	if child.Outcome != applications.OutcomeApplied || child.Reason != "update_ready" || len(child.StagedImages) != 1 {
		t.Fatalf("Undo: %+v", child)
	}
	if out := os.Getenv("OA_READ_AFTER_UNDO_MARKS"); out != "" {
		body, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
		if err != nil || os.WriteFile(out, body, 0o600) != nil {
			t.Fatal(err)
		}
	}
	program := updatedProgram(request.Members[0])
	stage := child.StagedImages[0].Program
	if err := os.Rename(program, stage+".previous"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, program); err != nil {
		t.Fatal(err)
	}
	if restored := run.d.commitAgentUpdate(run.ctx, run.f.panel, child.Intent); restored.Outcome != applications.OutcomeApplied || len(restored.Enrollments) != 1 {
		t.Fatalf("Undo commit: %+v", restored)
	}
	from := func(source string) applications.AgentUpdateRequest {
		if err := os.WriteFile(request.SourceProgram, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		next := request
		next.Members = nil
		for _, m := range request.Members {
			if err := os.WriteFile(m.StagedProgram, []byte(source), 0o600); err != nil {
				t.Fatal(err)
			}
			cur := run.d.currentAgentEnrollment(run.ctx, m.Application)
			if cur.Enrollment == nil {
				t.Fatal(m.Application, cur)
			}
			next.Members = append(next.Members, applications.AgentUpdateMember{Application: m.Application, ExpectedRevision: cur.Enrollment.Revision, StagedProgram: m.StagedProgram})
		}
		run.d.agentImages.forget()
		return next
	}
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, from("third installed gateway")); got.Reason != "not_now" || got.Intent != child.Intent {
		t.Fatalf("prepare from the source installed at the Undo: %+v", got)
	}
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, from("fourth installed gateway")); got.Outcome != applications.OutcomeApplied || got.Reason == "not_now" {
		t.Fatalf("prepare from a newer source: %+v", got)
	}
}
