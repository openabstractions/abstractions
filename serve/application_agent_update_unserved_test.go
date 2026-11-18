package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// An approved, uncommitted update that 0.9.1 preview 4 left with Claude,
// Codex and OpenCode is retired at start, because the helper update batch no
// longer serves Codex: the batch then prepares a new update for Claude and
// OpenCode in the same run, every enrollment stays, and the next start finds
// nothing to retire.
func TestStartRetiresAnUpdateNamingAConnectionNoLongerUpdated(t *testing.T) {
	titles := map[string]string{"oa-claude-integration": "Claude Code integration", "oa-codex-integration": "Codex integration", "oa-opencode-integration": "OpenCode integration"}
	run, request := unservedFixture(t)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if pending.Outcome != applications.OutcomeApplied || pending.Question == "" || len(pending.StagedImages) != 3 {
		t.Fatalf("prepare: %+v", pending)
	}
	answer(t, run.f, pending.Question, "update")
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("retained update: %+v", got)
	}
	served := applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-claude-integration"}}}
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	if _, err := os.Lstat(request.Members[1].StagedProgram); !os.IsNotExist(err) {
		t.Fatalf("codex staged copy stays after retire: %v", err)
	}
	if _, err := os.Lstat(request.Members[0].StagedProgram); err != nil {
		t.Fatalf("claude staged copy removed: %v", err)
	}
	for start := range 2 {
		run.f.a.keepAgentEnrollments(run.ctx, run.d)
		if got := run.d.findAgentUpdate(run.ctx, run.f.panel, served); got.Outcome != applications.OutcomeUnknown || got.Intent != "" {
			t.Fatalf("start %d: retained update still found: %+v", start, got)
		}
		for name := range titles {
			if got := run.d.currentAgentEnrollment(run.ctx, name); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
				t.Fatalf("start %d: %s enrollment %+v", start, name, got)
			}
		}
	}
	if out := os.Getenv("OA_READ_AFTER_MARKS"); out != "" {
		body, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
		if err != nil || os.WriteFile(out, body, 0o600) != nil {
			t.Fatal(err)
		}
	}
	next := request
	next.Members = []applications.AgentUpdateMember{request.Members[0], request.Members[2]}
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, next); got.Outcome != applications.OutcomeApplied || got.Intent == "" || got.Intent == pending.Intent || len(got.StagedImages) != 2 {
		t.Fatalf("new update for the served connections: %+v", got)
	}
}

func unservedFixture(t *testing.T) (*selfRegisteredRun, applications.AgentUpdateRequest) {
	titles := map[string]string{"oa-claude-integration": "Claude Code integration", "oa-codex-integration": "Codex integration", "oa-opencode-integration": "OpenCode integration"}
	return agentUpdateFixtureNamed(t, nil, titles, "oa-claude-integration", "oa-codex-integration", "oa-opencode-integration")
}

// An update whose images are already in place stays at start, so its commit
// moves the enrollments to the new images.
func TestStartKeepsAPublishedUpdateForItsCommit(t *testing.T) {
	run, request := unservedFixture(t)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	answer(t, run.f, pending.Question, "update")
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("retained update: %+v", got)
	}
	publishAgentUpdateFixture(t, request)
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Reason != "updated" || len(got.Enrollments) != 3 {
		t.Fatalf("commit after start: %+v", got)
	}
}

// Retiring an update leaves a member's own committed update in place.
func TestStartRetireKeepsAMembersCommittedUpdate(t *testing.T) {
	run, request := unservedFixture(t)
	first := request
	first.Members = []applications.AgentUpdateMember{request.Members[1], request.Members[2]}
	u1 := run.d.prepareAgentUpdate(run.ctx, run.f.panel, first)
	answer(t, run.f, u1.Question, "update")
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, u1.Intent); got.Reason != "update_ready" {
		t.Fatalf("first update: %+v", got)
	}
	publishAgentUpdateFixture(t, first)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, u1.Intent); got.Reason != "updated" {
		t.Fatalf("first commit: %+v", got)
	}
	if err := os.WriteFile(request.SourceProgram, []byte("newer installed gateway"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := request
	second.Members = nil
	for _, m := range request.Members {
		if err := os.WriteFile(m.StagedProgram, []byte("newer installed gateway"), 0o600); err != nil {
			t.Fatal(err)
		}
		cur := run.d.currentAgentEnrollment(run.ctx, m.Application)
		if cur.Enrollment == nil {
			t.Fatal(m.Application, cur)
		}
		second.Members = append(second.Members, applications.AgentUpdateMember{Application: m.Application, ExpectedRevision: cur.Enrollment.Revision, StagedProgram: m.StagedProgram})
	}
	run.d.agentImages.forget()
	u2 := run.d.prepareAgentUpdate(run.ctx, run.f.panel, second)
	if u2.Intent == "" || u2.Intent == u1.Intent {
		t.Fatalf("second update: %+v", u2)
	}
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	codex := applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-codex-integration"}}}
	if got := run.d.findAgentUpdate(run.ctx, run.f.panel, codex); got.Intent != u1.Intent {
		t.Fatalf("the committed update of Codex and OpenCode is gone: %+v", got)
	}
	claude := applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-claude-integration"}}}
	if got := run.d.findAgentUpdate(run.ctx, run.f.panel, claude); got.Intent == u2.Intent {
		t.Fatalf("the update naming Codex stays: %+v", got)
	}
}

// A member whose program is gone holds no staged image: the start retires
// the update, and Claude and OpenCode update afterwards.
func TestStartRetiresAnUpdateWhoseCodexProgramIsGone(t *testing.T) {
	run, request := unservedFixture(t)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	answer(t, run.f, pending.Question, "update")
	codex := request.Members[1].StagedProgram[:len(request.Members[1].StagedProgram)-len(".staged")]
	if err := os.Remove(codex); err != nil {
		t.Fatal(err)
	}
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	claude := applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: "oa-claude-integration"}}}
	if got := run.d.findAgentUpdate(run.ctx, run.f.panel, claude); got.Intent != "" {
		t.Fatalf("update with a gone program stays: %+v", got)
	}
	next := request
	next.Members = []applications.AgentUpdateMember{request.Members[0], request.Members[2]}
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, next); got.Intent == "" || got.Intent == pending.Intent {
		t.Fatalf("new update for Claude and OpenCode: %+v", got)
	}
}

// A preview-4 batch that placed Claude's and OpenCode's images and stopped
// before Codex's commits after 0.9.1 replaced the source program: Codex
// stays at its old image, enrollment and pins, and leaves the update; Claude
// and OpenCode already run their staged images and are enrolled at them.
func TestCommitFinishesAnUnservedMemberStillAtItsOldImage(t *testing.T) {
	run, request := unservedFixture(t)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	answer(t, run.f, pending.Question, "update")
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("retained update: %+v", got)
	}
	codexBefore := run.d.unconfirmed["oa-codex-integration"]
	served := request
	served.Members = []applications.AgentUpdateMember{request.Members[0], request.Members[2]}
	publishAgentUpdateFixture(t, served)
	replaceUpdateSource(t, run, request)
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Outcome != applications.OutcomeApplied || got.Reason != "updated" || len(got.Enrollments) != 2 {
		t.Fatalf("commit: %+v", got)
	}
	for _, m := range served.Members {
		mark := run.d.unconfirmed[m.Application]
		program := m.StagedProgram[:len(m.StagedProgram)-len(".staged")]
		now, err := updateImage(run.ctx, program)
		if err != nil || mark.ProgramKey != now.Key || mark.Agent == nil || mark.Agent.State != "enrolled" {
			t.Fatalf("%s enrollment %+v at %+v (%v)", m.Application, mark, now, err)
		}
	}
	codex := run.d.unconfirmed["oa-codex-integration"]
	if codex.ProgramKey != codexBefore.ProgramKey || codex.RegistrationRevision != codexBefore.RegistrationRevision || codex.Agent == nil || codex.Agent.State != "enrolled" || codex.Agent.UpdateReservation != "" {
		t.Fatalf("codex changed: before %+v after %+v", codexBefore, codex)
	}
	if _, err := os.Lstat(request.Members[1].StagedProgram); !os.IsNotExist(err) {
		t.Fatalf("codex staged copy stays: %v", err)
	}
	if again := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); again.Reason != "updated" || len(again.Enrollments) != 2 {
		t.Fatalf("commit replay: %+v", again)
	}
	if out := os.Getenv("OA_READ_AFTER_COMMIT"); out != "" {
		body, err := os.ReadFile(filepath.Join(run.d.dir, selfRegisteredFile))
		if err != nil || os.WriteFile(out, body, 0o600) != nil {
			t.Fatal(err)
		}
	}
}

// The reverse crash after 0.9.1 replaced the source program: Codex's image
// was placed and Claude's and OpenCode's were not. Codex finishes at the
// image it runs; Claude and OpenCode leave the update with their enrollments
// as they are, for the monitor's fresh update.
func TestCommitKeepsAnUnservedMemberWhoseNewImageIsPlaced(t *testing.T) {
	run, request := unservedFixture(t)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	answer(t, run.f, pending.Question, "update")
	only := request
	only.Members = []applications.AgentUpdateMember{request.Members[1]}
	publishAgentUpdateFixture(t, only)
	replaceUpdateSource(t, run, request)
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	before := map[string]selfMark{}
	for _, m := range []applications.AgentUpdateMember{request.Members[0], request.Members[2]} {
		before[m.Application] = run.d.unconfirmed[m.Application]
	}
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Reason != "updated" || len(got.Enrollments) != 1 || got.Enrollments[0].Application != "oa-codex-integration" {
		t.Fatalf("commit: %+v", got)
	}
	program := request.Members[1].StagedProgram[:len(request.Members[1].StagedProgram)-len(".staged")]
	now, err := updateImage(run.ctx, program)
	if mark := run.d.unconfirmed["oa-codex-integration"]; err != nil || mark.ProgramKey != now.Key {
		t.Fatalf("codex enrollment %+v at %+v (%v)", mark, now, err)
	}
	for name, was := range before {
		if mark := run.d.unconfirmed[name]; mark.ProgramKey != was.ProgramKey || mark.RegistrationRevision != was.RegistrationRevision || mark.Agent.UpdateReservation != "" {
			t.Fatalf("%s changed: before %+v after %+v", name, was, mark)
		}
	}
}

// replaceUpdateSource writes 0.9.1's program over the source program the
// update was prepared from, as installing 0.9.1 does.
func replaceUpdateSource(t *testing.T, run *selfRegisteredRun, request applications.AgentUpdateRequest) {
	t.Helper()
	if err := os.WriteFile(request.SourceProgram, []byte("0.9.1 installed gateway"), 0o600); err != nil {
		t.Fatal(err)
	}
	run.d.agentImages.forget()
}

// A placed Codex member whose companion declaration 0.9.1 no longer reads
// leaves Ready and the Undo notice to the served members.
func TestReadyIgnoresAnUnservedMembersCompanions(t *testing.T) {
	run, request := unservedFixture(t)
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	answer(t, run.f, pending.Question, "update")
	publishAgentUpdateFixture(t, request)
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "updated" || len(got.Enrollments) != 3 {
		t.Fatalf("commit: %+v", got)
	}
	producer := run.d.agentCompanionProducer.(*agentCompanionFixture)
	producer.refused, producer.current = "oa-codex-integration", true
	got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent)
	if got.Phase == nil || *got.Phase != applications.AgentUpdatePhaseReady {
		t.Fatalf("ready: %+v", got)
	}
	notices, _, err := run.f.a.book.NotificationHistory()
	if err != nil || len(notices) != 1 {
		t.Fatalf("notices %+v (%v)", notices, err)
	}
}

// Whether a member is no longer served is read from its raw name, so a
// connection that left the catalogue is still recognized as OpenAbstractions'.
func TestAgentUpdateUnservedReadsTheRawName(t *testing.T) {
	for name, want := range map[string]bool{
		"oa-claude-integration":                                  false,
		"oa-claude-integration-0123456789abcdef0123456789abcdef": false,
		"oa-codex-integration":                                   true,
		"oa-codex-integration-0123456789abcdef0123456789abcdef":  true,
		"oa-gone-integration":                                    true,
		"oa-gone-integration-0123456789abcdef0123456789abcdef":   true,
		"notes":                                                  false,
		"oa-codex-integration-xyz":                               false,
	} {
		if got := agentUpdateUnserved(name); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}
