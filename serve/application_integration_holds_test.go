package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
)

// integrationManifest is the part of an application manifest Connect reads
// to write its rules.
type integrationManifest struct {
	Name     string `json:"name"`
	Requests []struct {
		Action   string          `json:"action"`
		Resource json.RawMessage `json:"resource"`
	} `json:"requests"`
}

func readIntegrationManifest(t *testing.T, name string) integrationManifest {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "integration-manifests", name))
	if err != nil {
		t.Fatal(err)
	}
	var manifest integrationManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(name, err)
	}
	return manifest
}

// Connect writes the card and memory holds an integration's manifest
// requests, and a receiver name only as the Connecting app's own name. Each
// integration's own tests check that its real manifest makes these requests
// (adopter-claude and adopter-codex TestManifestRequestsItsHoldsAndItsReceiverName,
// adopter-opencode and adopter-comfyui ConnectorRequests).
func TestConnectWritesHoldsAndOnlyItsOwnReceiverName(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"example-agent.json", "example-app.json"} {
		manifest := readIntegrationManifest(t, name)
		written, receivers := map[string]bool{}, 0
		for _, r := range manifest.Requests {
			request := registration.RequestedPermission{Action: r.Action, Resource: registration.Raw(r.Resource)}
			switch r.Action {
			case resourceservice.ActionHold:
				if resource, ok := connectLegacyRequest(catalog, manifest.Name, request, grants.TierFacts{}); ok {
					written[resource] = true
				}
			case grants.ApplicationReceiveAction:
				receivers++
				if resource, ok := connectLegacyRequest(catalog, manifest.Name, request, grants.TierFacts{}); !ok || resource != "app:"+manifest.Name {
					t.Errorf("%s: Connect does not write its own name: %q %v", name, resource, ok)
				}
				if _, ok := connectLegacyRequest(catalog, "another-app", request, grants.TierFacts{}); ok {
					t.Errorf("%s: another app's Connect writes this name", name)
				}
			}
		}
		for _, resource := range []string{instrument.Card0, instrument.Memory} {
			if !written[resource] {
				t.Errorf("%s: Connect writes no hold on %s", name, resource)
			}
		}
		if name == "example-agent.json" && receivers != 1 {
			t.Errorf("%s: %d receiver name requests", name, receivers)
		}
	}
}
