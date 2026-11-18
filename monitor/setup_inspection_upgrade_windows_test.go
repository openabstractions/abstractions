//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Preview 20261206.1's upgrade from 0.8.1: OpenCode with OA, which 0.8.1
// registered and never connected, has no integration row
// (adopters-declared-only 1.6) and shows on Apps as its registered app. The
// installed Panel's integrations readback carries both of Apps' reads, and
// the Sandbox check finds the carried-over app in the second.
func TestSetupInspectionShowsAppsAnEarlierReleaseRegistered(t *testing.T) {
	own(t)
	stubOverviewMachine(t)
	stubEnrolled(t)
	carried := fwire.ApplicationEntry{Scope: fwire.ScopeLocal, Instances: []fwire.ApplicationInstance{},
		Descriptor: fwire.ApplicationDescriptor{Name: "opencode", Title: "OpenCode with OA",
			Program: filepath.Join(t.TempDir(), "Programs", "@opencode-aidesktop", "OpenCode.exe")}}
	panelConfigRuntimeWith(t, func(options *host.Options) {
		endpoint := options.ConfigEndpoint + "-upgrade-apps"
		listener, err := listen.Listen(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		options.Applications = &appsProcessDirectory{listener: listener, page: fwire.ApplicationPage{
			Outcome: fwire.ApplicationOutcomePage, Cursor: "upgrade", Applications: []fwire.ApplicationEntry{carried}}}
		options.ApplicationsEndpoint = endpoint
	})
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	var output bytes.Buffer
	if err := inspectInstalledSetup(t.Context(), &output, &servicePanel{setupJournal: &journal}, "integrations", ""); err != nil {
		t.Fatal(err)
	}
	var reply map[string]json.RawMessage
	if err := json.Unmarshal(output.Bytes(), &reply); err != nil || len(reply) != 5 || reply[integrationReleasesInspection] == nil {
		t.Fatalf("integrations readback %s: %v", output.Bytes(), err)
	}
	var integrations struct {
		Integrations []setupIntegration `json:"integrations"`
	}
	if err := json.Unmarshal(reply["/setup/integrations"], &integrations); err != nil ||
		slices.ContainsFunc(integrations.Integrations, func(row setupIntegration) bool { return row.ID == "opencode" }) {
		t.Fatalf("integration rows: %+v, %v", integrations, err)
	}
	var apps appsRegistrationPage
	if err := json.Unmarshal(reply[appsRegistrationsInspection], &apps); err != nil || apps.Outcome != "page" ||
		!slices.ContainsFunc(apps.Entries, func(e appsRegistration) bool { return e.Name == "opencode" && e.Title == "OpenCode with OA" }) {
		t.Fatalf("registered apps: %+v, %v", apps, err)
	}
	var rows appsRowsPage
	if err := json.Unmarshal(reply[appsRowsInspection], &rows); err != nil {
		t.Fatalf("Apps rows: %s, %v", reply[appsRowsInspection], err)
	}
}
