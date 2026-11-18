package main

import (
	"strings"
	"testing"
)

// The agent start page opens the app's own page, whose Turn on connects it;
// no Panel page asks to keep an app as an assistant.
func TestAgentStartOpensTheAppPage(t *testing.T) {
	run, err := newPanelRun(t.Context(), "agent:opencode")
	if err != nil {
		t.Fatal(err)
	}
	if run.start.path != "/app/opencode" {
		t.Fatal(run.start.path)
	}
	for _, bad := range []string{"agent:", "agent:../opencode", "agent:opencode/agent", "agent:opencode?enabled=true"} {
		if _, err := parsePanelStartPage(bad); err == nil {
			t.Fatalf("accepted %q", bad)
		}
	}
	for name, page := range panelPages() {
		for _, word := range []string{"Keep as assistant", "kept this exact program", "Assistant identity"} {
			if strings.Contains(page, word) {
				t.Errorf("page %s says %q", name, word)
			}
		}
	}
}
