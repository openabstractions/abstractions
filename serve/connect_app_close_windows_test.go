//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// Close returns after the settings write Turn on started, and the next
// start over the same folder reads the app connected.
func TestCloseWaitsForTurnOnSettingsWrite(t *testing.T) {
	run, root := newIntegrationRun(t)
	placeIntegration(t, run, root)
	run.discover(t)
	entry, _, ok := run.entry()
	if !ok {
		t.Fatal("the installed integration is not registered")
	}
	host := closableHost(&applicationsHost{directory: run.d, v3: &applicationV3Gateway{directory: run.d, policy: run.f.a.rights}})
	allow := func() error { return nil }
	run.d.operator = func(program string) bool { return oasetup.SamePrograms(program, run.f.panel.Program) }
	removed := run.d.removeForPerson(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: entry.Revision}, allow)
	if removed.Outcome != applications.OutcomeApplied {
		t.Fatalf("turn off: %+v", removed)
	}
	on := host.turnOn(run.ctx, run.f.panel, applications.ChangeRequest{Application: "comfyui", ExpectedRevision: removed.Revision}, allow)
	if on.Outcome != applications.ConnectOutcomeApplied && on.Outcome != applications.ConnectOutcomeUnchanged {
		t.Fatalf("turn on: %+v", on)
	}
	if err := host.Close(); err != nil {
		t.Fatal(err)
	}
	row := func(when string) applications.ApplicationConnection {
		page := run.d.observeConnections(t.Context(), run.f.panel, "", 0, allow)
		if len(page.Applications) != 1 {
			t.Fatalf("the Apps page %s: %+v", when, page)
		}
		return page.Applications[0]
	}
	if r := row("when Close returned"); r.State == applications.ConnectionStateFailed {
		t.Fatalf("the stop was recorded as a failure: %+v", r)
	}
	file := run.d.connections.file
	run.d.connections = appConnections{}
	run.d.connections.open(file)
	if r := row("after the next start"); r.State != applications.ConnectionStateConnected {
		t.Fatalf("after the next start: %+v", r)
	}
}
