package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A real removal ends the pending stage an unfinished commit left and every
// committed record, while it holds the scope's exclusion. Everything else in
// the upgrade folder stays, and the pruned folder can then go.
func TestRemovalRetiresProviderPredecessorRecords(t *testing.T) {
	x := newTestExclusion(t)
	holder := holderFor(7)
	// A removal with nothing to retire neither locks nor recreates the scope.
	if err := retireProviderInstallPredecessors("machine", holder, x.env); err != nil || fileExists(filepath.Join(x.dir, "machine")) {
		t.Fatalf("an empty scope: %v", err)
	}
	if err := x.env.begin("machine", []string{machineFolder}, holder); err != nil {
		t.Fatal(err)
	}
	path, err := x.env.path("machine")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	records := []string{providerPredecessorPath(path, "pending"), providerPredecessorPath(path, providerNewProductCode)}
	kept := []string{filepath.Join(dir, "installer-actions.txt"), filepath.Join(dir, "provider-predecessor-other.json")}
	for _, name := range append(append([]string(nil), records...), kept...) {
		if err := os.WriteFile(name, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := retireProviderInstallPredecessors("machine", holderFor(8), x.env); err == nil || !fileExists(records[0]) {
		t.Fatalf("another installer removed the records: %v", err)
	}
	if err := retireProviderInstallPredecessors("machine", holder, x.env); err != nil {
		t.Fatal(err)
	}
	for _, name := range records {
		if fileExists(name) {
			t.Fatalf("%s outlived the removal", name)
		}
	}
	for _, name := range append(kept, path) {
		if !fileExists(name) {
			t.Fatalf("%s was removed", name)
		}
	}
	for _, name := range kept {
		if err := os.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	if err := x.env.remove(path); err != nil {
		t.Fatal(err)
	}
	if err := pruneUpgradeScratch(dir); err != nil || fileExists(dir) || fileExists(filepath.Dir(dir)) {
		t.Fatalf("the emptied upgrade folder stayed: %v", err)
	}
}
