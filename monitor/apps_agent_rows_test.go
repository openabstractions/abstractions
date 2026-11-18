package main

import (
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// Each agent with both its host app and its helper registered lists as one
// row: the host's program, the agent's title, and the helper's page, whose
// Connect runs the agent enrollment.
func TestAppsListEachAgentOnceWithTheHelpersConnect(t *testing.T) {
	for _, agent := range integrations.All() {
		helper := integrations.HelperOf(agent.Name)
		host := `C:\Host\` + agent.Name + `.exe`
		rows := mergeAgentHostRows([]appsRegistration{
			{Name: "other", Program: `C:\Other.exe`, Title: "Other"},
			{Name: helper, Program: `C:\Program Files\OpenAbstractions\integrations\` + helper + `\` + helper + `.exe`, Title: agent.Title + " integration"},
			{Name: agent.Name, Program: host, Title: agent.Title + " with OA"},
		})
		if len(rows) != 2 || rows[0].Name != "other" {
			t.Fatalf("%s: %+v", agent.Name, rows)
		}
		row := rows[1]
		if row.Name != helper || row.Title != agent.Title || row.Program != host {
			t.Fatalf("%s: %+v", agent.Name, row)
		}
		if party, ok := appConnectAgent(row.Name); !ok || string(party) != agent.Name {
			t.Fatalf("%s: the row's page Connect enrolls %q", agent.Name, party)
		}
	}
	// A helper whose host app is not registered keeps its own row.
	alone := mergeAgentHostRows([]appsRegistration{{Name: integrations.HelperOf("opencode"), Title: "OpenCode integration"}})
	if len(alone) != 1 || alone[0].Title != "OpenCode integration" {
		t.Fatal(alone)
	}
}
