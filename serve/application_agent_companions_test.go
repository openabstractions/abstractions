package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// recordedCompanions is a companion declaration in the form 0.9.0 and the
// 0.9.1 previews kept in a mark: the helper's path and its file key.
func recordedCompanions(t *testing.T, program, key string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal([]string{program, key})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// editMarks rewrites the stored self marks as an earlier release left them.
func editMarks(t *testing.T, run *selfRegisteredRun, edit func(marks map[string]selfMark)) {
	t.Helper()
	if !run.d.lock(run.ctx) {
		t.Fatal("directory lock")
	}
	err := run.d.withRegistrationStorageLocked(run.ctx, func(legacy map[string]wire.ApplicationDescriptor) error {
		marks, base, err := run.d.readSelfMarksAtDescriptorLocked(run.ctx)
		if err != nil {
			return err
		}
		edit(marks)
		run.d.selfBase = base
		return run.d.persistUnconfirmedAtDescriptorLocked(run.ctx, marks, legacy)
	})
	run.d.unlock()
	if err != nil {
		t.Fatal(err)
	}
}

// A connection kept with a companion declaration updates its helper as an
// image-only maintenance update: no question, Ready on the helper, and the
// declaration is no longer carried. No Undo is offered.
func TestAKeptCompanionDeclarationIsIgnoredByTheUpdate(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	editMarks(t, run, func(marks map[string]selfMark) {
		for _, m := range request.Members {
			mark := marks[m.Application]
			a := *mark.Agent
			a.Companions = recordedCompanions(t, mark.Program, mark.ProgramKey)
			mark.Agent = &a
			marks[m.Application] = mark
		}
	})
	prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if prepared.Outcome != applications.OutcomeApplied || prepared.Reason != "update_ready" || prepared.Question != "" {
		t.Fatalf("prepare: %+v", prepared)
	}
	publishAgentUpdateFixture(t, request)
	ready := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent)
	if ready.Phase == nil || *ready.Phase != applications.AgentUpdatePhaseReady {
		t.Fatalf("ready: %+v", ready)
	}
	for _, m := range request.Members {
		if got := run.d.unconfirmed[m.Application].Agent.Companions; len(got) != 0 {
			t.Fatalf("%s still carries %s", m.Application, got)
		}
	}
	undoUpdate(t, run, run.d.unconfirmed[prepared.StagedImages[0].Application].Agent.Update.ID, ready)
}

// companions090 reads testdata/companions-090/unfinished.json: the companion
// fields of two members of an update the code at cca2f3d2ef committed and left
// short of Ready, written by print090_companions_test.go.txt beside it run
// there with OA_PRINT_090_OUT naming a folder:
//
//	git worktree add --detach .forks/w/print-090-companions cca2f3d2ef
//	cp serve/testdata/companions-090/print090_companions_test.go.txt .forks/w/print-090-companions/serve/print090_companions_test.go
//	cd .forks/w/print-090-companions/serve && go test -run '^TestPrint090Companions$' -count=1 .
//
// The helper folder and file keys are written as {folder} and
// {key:<application>:old|staged}; c's own take their place.
func companions090(t *testing.T, c agentUpdateCapture) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "companions-090", "unfinished.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	fields, ok := all[c.Application]
	if !ok {
		t.Fatalf("no 0.9.0 record for %s", c.Application)
	}
	folder := filepath.Dir(c.Old.Program)
	for name, value := range fields {
		text := string(value)
		escaped := strings.ReplaceAll(folder, `\`, `\\`)
		if name == "CompanionBackup" {
			escaped = strings.ReplaceAll(escaped, `\`, `\\`)
		}
		text = strings.ReplaceAll(text, "{folder}", escaped)
		text = strings.ReplaceAll(text, "{key:"+c.Application+":old}", c.Old.Key)
		text = strings.ReplaceAll(text, "{key:"+c.Application+":staged}", c.Staged.Key)
		var compact bytes.Buffer
		if err := json.Compact(&compact, []byte(text)); err != nil {
			t.Fatal(err)
		}
		fields[name] = compact.Bytes()
	}
	return fields
}

// An update the code at cca2f3d2ef committed with companions and left short
// of Ready finishes on this release: Ready on the helper alone, its records
// kept as written, and no Undo is offered.
func TestAnUnfinishedUpdateWithCompanionsFinishes(t *testing.T) {
	run, request := agentMaintenanceFixture(t)
	prepared := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if prepared.Reason != "update_ready" {
		t.Fatalf("prepare: %+v", prepared)
	}
	publishAgentUpdateFixture(t, request)
	if committed := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent); committed.Reason != "updated" {
		t.Fatalf("commit: %+v", committed)
	}
	anchor := prepared.StagedImages[0].Application
	written := map[string]map[string]json.RawMessage{}
	editMarks(t, run, func(marks map[string]selfMark) {
		update := *marks[anchor].Agent.Update
		update.ReadyAt = 0
		update.Members = append([]agentUpdateCapture(nil), update.Members...)
		for i, c := range update.Members {
			fields := companions090(t, c)
			written[c.Application] = fields
			update.Members[i].CompanionsBefore = fields["CompanionsBefore"]
			update.Members[i].CompanionsAfter = fields["CompanionsAfter"]
			update.Members[i].CompanionBackup = fields["CompanionBackup"]
			if update.Members[i].Maintenance != nil {
				kept := *update.Members[i].Maintenance
				kept.CompanionDigest = companionDeclarationDigest(fields["CompanionsBefore"])
				update.Members[i].Maintenance = &kept
			}
		}
		for _, c := range update.Members {
			mark := marks[c.Application]
			a := *mark.Agent
			a.Companions = written[c.Application]["companions"]
			if c.Application == anchor {
				a.Update = &update
			}
			mark.Agent = &a
			marks[c.Application] = mark
		}
	})
	ready := run.d.commitAgentUpdate(run.ctx, run.f.panel, prepared.Intent)
	if ready.Phase == nil || *ready.Phase != applications.AgentUpdatePhaseReady {
		t.Fatalf("ready: %+v", ready)
	}
	parent := run.d.unconfirmed[anchor].Agent.Update
	for _, c := range parent.Members {
		want := written[c.Application]
		if string(c.CompanionsAfter) != string(want["CompanionsAfter"]) || string(c.CompanionBackup) != string(want["CompanionBackup"]) {
			t.Fatalf("%s: after %s backup %s", c.Application, c.CompanionsAfter, c.CompanionBackup)
		}
	}
	undoUpdate(t, run, parent.ID, ready)
}

// undoUpdate checks that the update's notice offers no Undo and that an
// Undo request answers unavailable.
func undoUpdate(t *testing.T, run *selfRegisteredRun, parent string, _ applications.AgentUpdateResult) {
	t.Helper()
	notices, _, err := run.f.a.book.NotificationHistory()
	if err != nil || len(notices) == 0 || len(notices[len(notices)-1].Request.Actions) != 0 {
		t.Fatalf("notices %+v (%v)", notices, err)
	}
	if child := run.d.prepareAgentUpdate(run.ctx, run.f.panel, applications.AgentUpdateRequest{UndoOf: parent}); child.Outcome != applications.OutcomeUnavailable {
		t.Fatalf("undo prepare: %+v", child)
	}
}
