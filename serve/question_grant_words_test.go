package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/grants"
)

// Every request an app can make that its question lists reads in the
// definition table's words, never as the raw action name.
func TestEveryListedRequestHasWords(t *testing.T) {
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{})
	if err != nil {
		t.Fatal(err)
	}
	facts := grants.TierFacts{LocalServer: func(string) bool { return true }, ListedRegistry: func(string) bool { return true }}
	resources := append([]string{"account", "app:target", "host:local-server", "job:inference", "job:download",
		"abstraction.job/acceptance@1", grants.ContentRemoveAccount}, grants.OutputProfileResources...)
	listed := 0
	var raw []string
	for _, definition := range catalog.Definitions() {
		for _, resource := range resources {
			encoded, _ := json.Marshal(resource)
			list := questionGrants(catalog, "editor", []registration.RequestedPermission{{Action: definition.Action, Resource: string(encoded)}}, facts, nil)
			if len(list) == 0 {
				continue
			}
			listed++
			if list[0].Words == definition.Action && !slices.Contains(raw, definition.Action+" "+list[0].Resource) {
				raw = append(raw, definition.Action+" "+list[0].Resource)
			}
		}
	}
	if listed == 0 {
		t.Fatal("no request was listed")
	}
	if len(raw) != 0 {
		t.Fatalf("these requests show their raw action name:\n%s", strings.Join(raw, "\n"))
	}
}
