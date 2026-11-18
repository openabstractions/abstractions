package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// declaredHostOperator answers ReadPanel with one app's kept Panel manifest.
type declaredHostOperator struct {
	applications.ApplicationsOperator
	app      string
	manifest *registrationwire.PanelManifest
}

func (o *declaredHostOperator) ReadPanel(app string) (applications.PanelReading, error) {
	if app != o.app {
		return applications.PanelReading{Outcome: applications.OutcomeUnknown, Application: app, Reason: "unknown"}, nil
	}
	return applications.PanelReading{Outcome: applications.OutcomePage, Application: app, Manifest: o.manifest, Reason: "page"}, nil
}

// Setup's desktop integration follows the app's declaration: the overview
// reads the official program from the agent_host of a kept Panel manifest
// (testdata holds the fields OpenCode's connector declares), carried over
// operator@1 ReadPanel's wire, and finds it in this account's local
// application data. Without that declaration, or with a
// host and no agent section, Setup shows no desktop app.
func TestSetupDesktopAppFollowsTheAppsDeclaration(t *testing.T) {
	stubOverviewMachine(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "declared-host-panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := registrationwire.DecodePanelManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	operator := &declaredHostOperator{app: manifest.Name, manifest: manifest}
	savedDoor, savedHosts := appPanelDoor, setupDeclaredHosts
	t.Cleanup(func() { appPanelDoor, setupDeclaredHosts = savedDoor, savedHosts })
	appPanelDoor = func(context.Context) (appPanelOperator, error) {
		return applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: operator}), nil
	}
	setupDeclaredHosts, desktopProgramPresent = readSetupDeclaredHosts, officialProgramPresent
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}

	facts := readOverview(t, p).DesktopIntegration
	if string(facts.App) != manifest.Name || !facts.Coding || facts.Installed {
		t.Fatalf("the declared app before its program is installed: %+v", facts)
	}
	local, err := layout.LocalAppData()
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(local, filepath.FromSlash(manifest.AgentHost.Program))
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(program)) })
	if err := os.WriteFile(program, []byte("declared program fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if facts = readOverview(t, p).DesktopIntegration; string(facts.App) != manifest.Name || !facts.Installed {
		t.Fatalf("the declared program on this computer: %+v", facts)
	}

	undeclared := *manifest
	undeclared.Panel = &registrationwire.PanelDeclaration{}
	operator.manifest = &undeclared
	if facts = readOverview(t, p).DesktopIntegration; facts.App != "" || facts.Installed {
		t.Fatalf("a host without an agent section: %+v", facts)
	}
	operator.app = "another-app"
	if facts = readOverview(t, p).DesktopIntegration; facts.App != "" {
		t.Fatalf("an app that declares nothing: %+v", facts)
	}
}
