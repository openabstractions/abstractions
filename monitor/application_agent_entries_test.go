package main

import (
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// Each catalogue entry the operator path registers counts as an agent under
// its own name; an entry that registers itself counts once it is enrolled.
// Every entry's helper counts as an agent.
func TestCatalogueEntriesThatCountAsAgents(t *testing.T) {
	want := map[string]bool{"claude": true, "codex": true, "opencode": false}
	entries := integrations.All()
	if len(entries) != len(want) {
		t.Fatalf("the catalogue has %d entries, the table %d", len(entries), len(want))
	}
	for _, e := range entries {
		agent, listed := want[e.Name]
		if !listed {
			t.Fatalf("entry %q has no row", e.Name)
		}
		if got := appIsAgent(e.Name, nil, nil); got != agent {
			t.Errorf("appIsAgent(%q) = %v, want %v", e.Name, got, agent)
		}
		if e.Application != "" && !appIsAgent(e.Application, nil, nil) {
			t.Errorf("helper %q is not an agent", e.Application)
		}
	}
}
