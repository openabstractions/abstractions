package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Tests run as if the installed core's integrations folder carried the
// Claude and OpenCode helpers, as on a computer with both installed; a test
// that reads a real folder sets agentHelperServed back.
func init() {
	agentHelperServed = func(base string) bool {
		return base == "oa-claude-integration" || base == "oa-opencode-integration"
	}
}

// placeIntegrationHelpers makes a temporary integrations folder holding the
// named helper images and has the update batch read it.
func placeIntegrationHelpers(t *testing.T, bases ...string) {
	t.Helper()
	root := t.TempDir()
	for _, base := range bases {
		file := base
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		if err := os.MkdirAll(filepath.Join(root, base), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, base, file), []byte("helper"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	savedRoots, savedServed := plug.IntegrationRoots, agentHelperServed
	plug.IntegrationRoots = func() []string { return []string{root} }
	agentHelperServed = product.AgentHelperServed
	t.Cleanup(func() { plug.IntegrationRoots, agentHelperServed = savedRoots, savedServed })
}

// An approved, uncommitted update staged for three helpers, one of which the
// integrations folder no longer carries, is retired at start: that member's
// staged copy goes, the members whose images are there keep theirs, every
// enrollment stays, and a new update for the served members follows.
func TestAStagedMemberWhoseImageTheCoreNoLongerCarriesIsRetired(t *testing.T) {
	run, request := unservedFixture(t)
	placeIntegrationHelpers(t, "oa-claude-integration", "oa-codex-integration")
	pending := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
	if pending.Outcome != applications.OutcomeApplied || pending.Question == "" || len(pending.StagedImages) != 3 {
		t.Fatalf("prepare: %+v", pending)
	}
	answer(t, run.f, pending.Question, "update")
	if got := run.d.commitAgentUpdate(run.ctx, run.f.panel, pending.Intent); got.Reason != "update_ready" {
		t.Fatalf("retained update: %+v", got)
	}
	run.f.a.keepAgentEnrollments(run.ctx, run.d)
	if _, err := os.Lstat(request.Members[2].StagedProgram); !os.IsNotExist(err) {
		t.Fatalf("the staged copy of the helper the folder no longer carries stays: %v", err)
	}
	for _, i := range []int{0, 1} {
		if _, err := os.Lstat(request.Members[i].StagedProgram); err != nil {
			t.Fatalf("staged copy of served %s removed: %v", request.Members[i].Application, err)
		}
	}
	served := applications.AgentUpdateRequest{Members: []applications.AgentUpdateMember{{Application: request.Members[0].Application}}}
	if got := run.d.findAgentUpdate(run.ctx, run.f.panel, served); got.Outcome != applications.OutcomeUnknown || got.Intent != "" {
		t.Fatalf("retained update still found: %+v", got)
	}
	for _, m := range request.Members {
		if got := run.d.currentAgentEnrollment(run.ctx, m.Application); got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStateEnrolled {
			t.Fatalf("%s enrollment %+v", m.Application, got)
		}
	}
	next := request
	next.Members = request.Members[:2]
	if got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, next); got.Outcome != applications.OutcomeApplied || got.Intent == "" || got.Intent == pending.Intent || len(got.StagedImages) != 2 {
		t.Fatalf("new update for the served members: %+v", got)
	}
}
