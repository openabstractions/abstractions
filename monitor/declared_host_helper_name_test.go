package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// A .38 installation keeps OpenCode's declaration only under its Connection
// package's helper name, oa-opencode-integration; the runtime answers
// unknown for "opencode". The Panel's connection read finds OpenCode's
// declared program there.
func TestTheDeclaredHostIsReadUnderTheIntegrationsHelperName(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "declared-host-panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := registrationwire.DecodePanelManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	helper := integrations.HelperOf("opencode")
	if helper != "oa-opencode-integration" {
		t.Fatalf("OpenCode's helper name is %q", helper)
	}
	operator := &declaredHostOperator{app: helper, manifest: manifest}
	savedDoor := appPanelDoor
	t.Cleanup(func() { appPanelDoor = savedDoor })
	appPanelDoor = func(context.Context) (appPanelOperator, error) {
		return applications.NewApplicationsOperatorClient(&applications.ApplicationsOperatorDispatcher{Handler: operator}), nil
	}
	official, ok := declaredHostOf(t.Context(), setup.AppID("opencode"))
	if !ok || official.LocalAppData != manifest.AgentHost.Program || official.Signer != manifest.AgentHost.Signer {
		t.Fatalf("the declared host of opencode: %+v %v", official, ok)
	}
	if _, ok := declaredHostOf(t.Context(), setup.AppID("example.unknown")); ok {
		t.Fatal("an app outside the catalogue and the registry has a declared host")
	}
}
