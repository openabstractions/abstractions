package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Tests read no integration check of this computer.
func init() {
	appIntegrationUpdates = func(*servicePanel, context.Context) []setup.IntegrationMaintenance { return nil }
}

// An app shows once under Your apps, also when the runtime reports it under
// two names. Add more leaves out what is not released yet. A row whose
// integration update waits for the app says so; one that could not update
// says so with Try again.
func TestAppsListShowsAnAppOnceAndItsIntegrationUpdate(t *testing.T) {
	listPath := filepath.Join(t.TempDir(), "apps.json")
	savedPath, savedStates, savedUpdates := appCatalogPath, appStates, appIntegrationUpdates
	t.Cleanup(func() { appCatalogPath, appStates, appIntegrationUpdates = savedPath, savedStates, savedUpdates })
	appCatalogPath = func() (string, error) { return listPath, nil }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return []applications.ApplicationConnection{
			{Application: "example.one", Title: "One", State: applications.ConnectionStateConnected, Running: true},
			{Application: "example.one", Title: "One", State: applications.ConnectionStateConnected},
			{Application: "example.two", Title: "Two", State: applications.ConnectionStateConnected},
		}, nil
	}
	target := &setup.IntegrationRelease{Version: "0.9.2"}
	appIntegrationUpdates = func(*servicePanel, context.Context) []setup.IntegrationMaintenance {
		return []setup.IntegrationMaintenance{{App: "example.one", NeedsUpdate: true, Target: target}, {App: "example.two", NeedsUpdate: true, Target: target}}
	}
	if err := os.WriteFile(listPath, []byte(`{"serial":1,"entries":[
	 {"application":"example.later","title":"Later","needs":"Not released yet"},
	 {"application":"example.soon","title":"Soon"},
	 {"application":"example.ready","title":"Ready","download":"https://example.test/r","installer_url":"https://example.test/r.exe"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows", "")
	var page appsRowsPage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if len(page.Yours) != 2 {
		t.Fatalf("Your apps: %+v", page.Yours)
	}
	if one := page.Yours[0]; one.Note != "Updates when you close One." || one.Button != "" {
		t.Errorf("a running app's waiting update: %+v", one)
	}
	if two := page.Yours[1]; two.Line != "Couldn't update OpenAbstractions for Two." || two.Button != "Try again" || two.Act != "update" || two.Note == "" {
		t.Errorf("an update that did not finish: %+v", two)
	}
	if len(page.More) != 1 || page.More[0].Application != "example.ready" {
		t.Errorf("Add more: %+v", page.More)
	}
}
