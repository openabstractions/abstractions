package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// placeEarlierCopy writes the test's own program where an earlier core
// placed app's helper in a fresh account, and answers its path.
func placeEarlierCopy(t *testing.T, app string) string {
	t.Setenv("APPDATA", t.TempDir())
	entry, ok := integrations.Named(app)
	if !ok {
		t.Fatalf("no integration %s", app)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	config, err := layout.SetupConfig()
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(config, "agent-integrations")
	if err := privatedir.Ensure(folder); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, entry.HelperImages["windows"])
	if err := os.WriteFile(path, source, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A helper an earlier core placed in the account, with no package record,
// counts as its integration installed while its agent enrollment names it,
// for every agent integration, and the call waits for its update.
func TestCopyPlacedByEarlierCoreCountsAsInstalled(t *testing.T) {
	for _, entry := range integrations.All() {
		t.Run(entry.Name, func(t *testing.T) {
			path := placeEarlierCopy(t, entry.Name)
			code := "{00000000-0000-0000-0000-000000000001}"
			table := []releases.Release{
				{UpgradeCode: code, App: entry.Name, Version: "0.9.0", MinCore: "0.9.0", CoreBelow: "0.9.1", Title: entry.Title,
					Contracts: []string{"abstraction.inference/image@1"}},
				{UpgradeCode: code, App: entry.Name, Version: "0.9.1", MinCore: "0.9.1", Installable: true,
					Contracts: []string{"abstraction.inference/image@1"}},
			}
			none := func(string) (string, string, bool, error) { return "", "", false, nil }
			enrolled := func(context.Context, string) (string, bool, error) { return path, true, nil }
			unenrolled := func(context.Context, string) (string, bool, error) { return path, false, nil }
			installed := releases.InstalledOrPlaced(t.Context(), table, none, releases.PlacedEnrolled(enrolled))
			version, title, ok, err := installed(code)
			if err != nil || !ok || version != releases.PlacedRelease || title != "OpenAbstractions for "+entry.Title {
				t.Fatalf("the placed copy read as %q %q %v %v", version, title, ok, err)
			}
			serves := func(c string) bool { return c == "abstraction.inference/image@1" }
			if apps := releases.WaitingFor(table, "0.9.1", serves, installed); len(apps) != 1 || apps[0] != entry.Name {
				t.Fatalf("the placed copy's integration does not wait for its update: %v", apps)
			}
			if apps := releases.WaitingFor(table, "0.9.1", serves, releases.InstalledOrPlaced(t.Context(), table, none, releases.PlacedEnrolled(unenrolled))); len(apps) != 0 {
				t.Fatalf("a copy its enrollment no longer names waits: %v", apps)
			}
		})
	}
}
