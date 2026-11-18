package main

import (
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

func TestAgentMaintenanceUndoRefusesCompetingClaimsAndAnswersUnavailable(t *testing.T) {
	run, _ := agentMaintenanceFixture(t)
	for _, request := range []applications.AgentUpdateRequest{{}, {UndoOf: strings.Repeat("a", 48), Members: []applications.AgentUpdateMember{{Application: "claimed"}}}, {UndoOf: strings.Repeat("a", 48), SourceProgram: "claimed-source"}} {
		got := run.d.prepareAgentUpdate(run.ctx, run.f.panel, request)
		if got.Outcome != applications.OutcomeInvalid || got.Intent != "" || len(got.StagedImages) != 0 || got.Question != "" {
			t.Fatal("invalid request disclosed intent", got)
		}
	}
	if got := run.d.findAgentUpdate(run.ctx, run.f.panel, applications.AgentUpdateRequest{}); got.Outcome != applications.OutcomeInvalid {
		t.Fatal("ordinary empty Find admitted", got)
	}
	// The operator learns that no Undo exists; a caller without operator
	// authority is refused before the request is read.
	for _, c := range []struct {
		subject rights.Subject
		want    applications.Outcome
	}{{run.f.panel, applications.OutcomeUnavailable}, {run.f.answerer, applications.OutcomeForbidden}} {
		got := run.d.prepareAgentUpdate(run.ctx, c.subject, applications.AgentUpdateRequest{UndoOf: strings.Repeat("a", 48)})
		if got.Outcome != c.want || got.Intent != "" || len(got.StagedImages) != 0 || got.Question != "" {
			t.Fatal("an Undo was prepared", got)
		}
	}
}
