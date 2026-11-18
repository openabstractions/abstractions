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

// Every shipped integration manifest requests its card and memory holds, and
// Connect writes each of them: the holds after Connect come from the manifest.
func TestIntegrationManifestsRequestTheirHolds(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"adopters/claude/cmd/oa-claude-integration/application-manifest.json",
		"adopters/codex/cmd/oa-codex-integration/application-manifest.json",
		"adopters/opencode/connector/application-manifest.json",
		"adopters/comfyui/connector/application-manifest.json",
	} {
		raw, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Requests []struct {
				Action   string          `json:"action"`
				Resource json.RawMessage `json:"resource"`
			} `json:"requests"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(path, err)
		}
		written := map[string]bool{}
		for _, r := range manifest.Requests {
			if r.Action != resourceservice.ActionHold {
				continue
			}
			if resource, ok := connectLegacyRequest(catalog, "", registration.RequestedPermission{Action: r.Action, Resource: registration.Raw(r.Resource)}, grants.TierFacts{}); ok {
				written[resource] = true
			}
		}
		for _, resource := range []string{instrument.Card0, instrument.Memory} {
			if !written[resource] {
				t.Errorf("%s: Connect writes no hold on %s", path, resource)
			}
		}
	}
}

// Each agent integration's manifest requests the receiver name it registers
// under, and Connect writes it only as the Connecting app's own name.
func TestAgentManifestsRequestTheirReceiverName(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"adopters/claude/cmd/oa-claude-integration/application-manifest.json",
		"adopters/codex/cmd/oa-codex-integration/application-manifest.json",
		"adopters/opencode/connector/application-manifest.json",
	} {
		raw, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		var manifest struct {
			Name     string `json:"name"`
			Requests []struct {
				Action   string          `json:"action"`
				Resource json.RawMessage `json:"resource"`
			} `json:"requests"`
		}
		if err := json.Unmarshal(raw, &manifest); err != nil {
			t.Fatal(path, err)
		}
		found := false
		for _, r := range manifest.Requests {
			if r.Action != grants.ApplicationReceiveAction {
				continue
			}
			request := registration.RequestedPermission{Action: r.Action, Resource: registration.Raw(r.Resource)}
			if resource, ok := connectLegacyRequest(catalog, manifest.Name, request, grants.TierFacts{}); !ok || resource != "app:"+manifest.Name {
				t.Errorf("%s: Connect does not write its own name: %q %v", path, resource, ok)
			}
			if _, ok := connectLegacyRequest(catalog, "another-app", request, grants.TierFacts{}); ok {
				t.Errorf("%s: another app's Connect writes this name", path)
			}
			found = true
		}
		if !found {
			t.Errorf("%s requests no receiver name", path)
		}
	}
}
