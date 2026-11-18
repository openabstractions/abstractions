package main

import (
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// An agent's row finds its program by the agent_host its list entry
// declares; a party the list gives no agent_host shows as not found.
func TestIntegrationPresenceReadsTheListsAgentHost(t *testing.T) {
	dir := t.TempDir()
	list := filepath.Join(dir, releases.InstalledTableName)
	doc := `{"serial":1,"entries":[{"application":"fixture","title":"Fixture","kind":"integration","agent_host":{"programs":["fixture-agent"]}}]}`
	if err := os.WriteFile(list, catalogDoc(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	program := filepath.Join(bin, "fixture-agent")
	if runtime.GOOS == "windows" {
		program += ".exe"
		t.Setenv("PATHEXT", ".EXE")
	}
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	saved := appCatalogPath
	appCatalogPath = func() (string, error) { return list, nil }
	t.Cleanup(func() { appCatalogPath = saved })
	if !integrationAgentPresent(t.Context(), "fixture") {
		t.Fatal("the declared program on PATH shows as not found")
	}
	if integrationAgentPresent(t.Context(), "other") {
		t.Fatal("a party without an agent_host in the list shows as present")
	}
}
