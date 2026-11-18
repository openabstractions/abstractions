package main

import (
	"testing"

	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The app page names an outdated integration only when the catalog has no
// update for it.
func TestOutdatedIntegrationLine(t *testing.T) {
	outdated := []setup.IntegrationMaintenance{{App: "comfyui", NeedsUpdate: true}}
	if got := outdatedIntegrationLine(outdated, "comfyui", "ComfyUI"); got != "ComfyUI needs a newer OpenAbstractions integration." {
		t.Fatalf("line %q", got)
	}
	ready := []setup.IntegrationMaintenance{{App: "comfyui", NeedsUpdate: true, Target: &setup.IntegrationRelease{Version: "0.9.1"}}}
	for _, results := range [][]setup.IntegrationMaintenance{ready, outdated} {
		app := "comfyui"
		if &results[0] == &outdated[0] {
			app = "opencode"
		}
		if got := outdatedIntegrationLine(results, app, "X"); got != "" {
			t.Fatalf("unexpected line %q for %s", got, app)
		}
	}
}
