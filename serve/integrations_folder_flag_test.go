package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// --integrations-folder belongs to an isolated runtime alone: the installed
// runtime refuses it with the reason, and an isolated one takes an absolute
// folder.
func TestIntegrationsFolderOnlyForAnIsolatedRuntime(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "integrations")
	refused := integrationsFolderFlag(runtimeFlags{integrationsFolder: folder, stateDir: t.TempDir()})
	if refused == nil || !strings.Contains(refused.Error(), "accepted only by an isolated runtime") {
		t.Fatalf("without --isolated: %v", refused)
	}
	if err := integrationsFolderFlag(runtimeFlags{integrationsFolder: "integrations", isolated: "x", stateDir: t.TempDir()}); err == nil {
		t.Fatal("a relative folder was taken")
	}
	if err := integrationsFolderFlag(runtimeFlags{integrationsFolder: folder, isolated: "x", stateDir: t.TempDir()}); err != nil {
		t.Fatalf("an isolated runtime: %v", err)
	}
}
