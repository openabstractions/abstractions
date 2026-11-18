package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// A failed connection reads in the app's title and plain sentences: the
// helper's name and the integration's reason word stay in the log.
func TestAFailedConnectionReadsInTheAppsTitle(t *testing.T) {
	for reason, want := range map[string]string{
		"unsupported": "Couldn't update OpenAbstractions for Codex. Codex's settings already start another program under the name OpenAbstractions, and that entry stays as it is.",
		"unavailable": "Couldn't update OpenAbstractions for Codex.",
	} {
		t.Run(reason, func(t *testing.T) {
			run, host, stand := connectAppRun(t, "")
			run.d.mu.Lock()
			// The row's title comes from the registered manifest.
			run.d.v3.decode = func([]byte, string, *oasetup.HeldApplicationManifest) (wire.ApplicationDescriptor, string, error) {
				return wire.ApplicationDescriptor{Name: "oa-codex-integration", Title: "Codex integration"}, "", nil
			}
			run.d.mu.Unlock()
			stand.refuse = reason
			if err := host.connectApp(t.Context(), run.d.owner, "oa-codex-integration", applications.ConnectedByTurnOn); err == nil {
				t.Fatal("a refused update connected")
			}
			row := connectionRowOf(t, run)
			if row.State != applications.ConnectionStateFailed || row.Reason != want {
				t.Fatalf("row %+v, want the failure %q", row, want)
			}
			if strings.Contains(row.Reason, "oa-codex-integration") || strings.Contains(row.Reason, reason) {
				t.Fatalf("the failure shows an internal word: %q", row.Reason)
			}
		})
	}
}
