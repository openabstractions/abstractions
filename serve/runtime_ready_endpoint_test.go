package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestAnIsolatedRuntimePublishesOnItsOwnEndpoint: the ready signal of an
// isolated runtime goes out on the endpoint it serves, which carries its
// name; the installed runtime's endpoint keeps its own channel.
func TestAnIsolatedRuntimePublishesOnItsOwnEndpoint(t *testing.T) {
	installed := runtimeFlags{endpointFor: func(service string) (string, error) { return `\\.\pipe\installed-` + service, nil }}
	isolated := installed
	isolated.isolated, isolated.stateDir = "ready-check", filepath.Join(t.TempDir(), "state")
	if err := isolateRuntime(&isolated, isolated.bootstrapEndpoint); err != nil {
		t.Fatal(err)
	}
	own, err := readyEndpoint(isolated)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := readyEndpoint(installed)
	if err != nil {
		t.Fatal(err)
	}
	if own != isolated.endpoint || own == shared || !strings.Contains(own, "ready-check") {
		t.Fatalf("an isolated runtime publishes on %q; it serves %q, the installed runtime %q", own, isolated.endpoint, shared)
	}
}
