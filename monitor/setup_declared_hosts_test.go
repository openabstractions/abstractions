package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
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

// Setup reads the official program of an app it keeps an integration
// release for from the agent_host of the app's kept Panel manifest
// (testdata holds the fields an agent integration declares), carried over
// operator@1 ReadPanel's wire, with no Setup choice for the app. Without
// that declaration, or with a host and no agent section, the app has none.
func TestSetupDesktopAppFollowsTheAppsDeclaration(t *testing.T) {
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
	setupDeclaredHosts = readSetupDeclaredHosts
	appPanelDoor = func(context.Context) (appPanelOperator, error) {
		return applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: operator}), nil
	}
	catalog := setup.NewCatalog()
	catalog.IntegrationReleases = []setup.IntegrationRelease{{App: setup.AppID(manifest.Name)}}
	for _, choice := range catalog.Choices {
		if choice.Application {
			t.Fatalf("the catalog has an app choice: %+v", choice)
		}
	}
	declared := setupDeclaredCatalog(t.Context(), catalog)
	host, ok := declared.OfficialProgram(setup.AppID(manifest.Name))
	if !ok || host.LocalAppData != manifest.AgentHost.Program || host.Signer != manifest.AgentHost.Signer {
		t.Fatalf("the declared program: %+v %v", host, ok)
	}

	undeclared := *manifest
	undeclared.Panel = &registrationwire.PanelDeclaration{}
	operator.manifest = &undeclared
	if _, ok := setupDeclaredCatalog(t.Context(), catalog).OfficialProgram(setup.AppID(manifest.Name)); ok {
		t.Fatal("a host without an agent section is an official program")
	}
	operator.app = "another-app"
	if _, ok := setupDeclaredCatalog(t.Context(), catalog).OfficialProgram(setup.AppID(manifest.Name)); ok {
		t.Fatal("an app that declares nothing has an official program")
	}
}
