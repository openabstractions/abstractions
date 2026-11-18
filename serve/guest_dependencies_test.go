package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func writeGuestJSON(t *testing.T, path string, value any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// installerSkips is the guest installer's own test for a folder (live run
// 2026-10-06, the guest's npm service): node_modules exists and every
// dependency package.json declares, plus the one it adds, is a dependency of
// package-lock.json's root package.
func installerSkips(t *testing.T, dir, adds string) bool {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "node_modules")); err != nil {
		return false
	}
	var manifest struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	var lock struct {
		Packages map[string]struct {
			Dependencies map[string]string `json:"dependencies"`
		} `json:"packages"`
	}
	for name, into := range map[string]any{"package.json": &manifest, "package-lock.json": &lock} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return false
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	declared := map[string]bool{adds: true}
	for name := range manifest.Dependencies {
		declared[name] = true
	}
	for name := range declared {
		if _, ok := lock.Packages[""].Dependencies[name]; !ok {
			return false
		}
	}
	return true
}

// TestSeedGuestDependenciesRecordsCarriedPeers: each peer the plugin package
// carries is recorded at its own version, so the guest's installer skips the
// folder; a peer the package lacks is not recorded.
func TestSeedGuestDependenciesRecordsCarriedPeers(t *testing.T) {
	root := t.TempDir()
	plugin := filepath.Join(root, "node_modules", "@oa", "adapter")
	writeGuestJSON(t, filepath.Join(plugin, "package.json"), map[string]any{"name": "@oa/adapter",
		"peerDependencies": map[string]string{"@guest/plugin": "^1.18.31", "absent-peer": "*"}})
	writeGuestJSON(t, filepath.Join(root, "node_modules", "@guest", "plugin", "package.json"),
		map[string]string{"name": "@guest/plugin", "version": "1.18.31"})
	config := filepath.Join(t.TempDir(), "config", "guest")
	if installerSkips(t, config, "@guest/plugin") {
		t.Fatal("an empty folder already satisfies the installer")
	}
	got, err := seedGuestDependencies(t.Context(), config, root, filepath.Join(plugin, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"@guest/plugin@1.18.31"}) {
		t.Fatalf("recorded %v", got)
	}
	if !installerSkips(t, config, "@guest/plugin") {
		t.Fatal("the guest's installer would still reach the registry")
	}
	if installerSkips(t, config, "absent-peer") {
		t.Fatal("a peer the package lacks was recorded")
	}
	// Seeding again is the same record.
	if again, err := seedGuestDependencies(t.Context(), config, root, filepath.Join(plugin, "package.json")); err != nil || !reflect.DeepEqual(again, got) {
		t.Fatalf("again %v %v", again, err)
	}
}

// TestSeedGuestDependenciesWithoutCarriedPeersWritesNothing: a plugin package
// that carries none of its peers leaves the guest's folder untouched.
func TestSeedGuestDependenciesWithoutCarriedPeersWritesNothing(t *testing.T) {
	root := t.TempDir()
	plugin := filepath.Join(root, "plugin")
	writeGuestJSON(t, filepath.Join(plugin, "package.json"), map[string]any{"peerDependencies": map[string]string{"@guest/plugin": "^1"}})
	config := filepath.Join(t.TempDir(), "guest")
	if got, err := seedGuestDependencies(t.Context(), config, root, filepath.Join(plugin, "package.json")); err != nil || got != nil {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := os.Stat(config); !os.IsNotExist(err) {
		t.Fatalf("the folder was written: %v", err)
	}
	writeGuestJSON(t, filepath.Join(root, "node_modules", "@guest", "plugin", "package.json"), map[string]string{"name": "other", "version": "1"})
	if _, err := seedGuestDependencies(t.Context(), config, root, filepath.Join(plugin, "package.json")); err == nil {
		t.Fatal("a peer folder naming another package was recorded")
	}
}

func TestSeedGuestDependenciesUsesTheInstallersRoster(t *testing.T) {
	plugin := filepath.Join(t.TempDir(), "plugin")
	manifest := filepath.Join(plugin, "package.json")
	writeGuestJSON(t, manifest, map[string]any{"peerDependencies": map[string]string{"other": "*"}})
	writeGuestJSON(t, filepath.Join(plugin, "node_modules", "other", "package.json"), map[string]string{"name": "other", "version": "9.0.0"})
	seed := filepath.Join(plugin, "installer", "guest-dependencies.json")
	writeGuestJSON(t, seed, map[string]string{"@guest/plugin": "1.18.34"})
	config := filepath.Join(t.TempDir(), "guest")
	got, err := seedGuestDependencies(t.Context(), config, plugin, manifest)
	if err != nil || !reflect.DeepEqual(got, []string{"@guest/plugin@1.18.34"}) {
		t.Fatalf("recorded %v, error %v", got, err)
	}
	if !installerSkips(t, config, "@guest/plugin") || installerSkips(t, config, "other") {
		t.Fatal("the box's npm records differ from the selected installer's roster")
	}
	writeGuestJSON(t, seed, map[string]string{})
	if got, err := seedGuestDependencies(t.Context(), config, plugin, manifest); err != nil || got != nil {
		t.Fatalf("explicitly empty installed roster used another layout: %v, error %v", got, err)
	}
	for name, path := range map[string][]string{
		"package.json":      {"dependencies"},
		"package-lock.json": {"packages", "", "dependencies"},
	} {
		raw, err := os.ReadFile(filepath.Join(config, name))
		if err != nil {
			t.Fatal(err)
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		for _, key := range path {
			object, ok := value.(map[string]any)
			if !ok {
				t.Fatalf("%s is missing %q in %s", name, key, raw)
			}
			value = object[key]
		}
		if dependencies, ok := value.(map[string]any); !ok || len(dependencies) != 0 {
			t.Fatalf("%s retains dependencies after reusing the home: %s", name, raw)
		}
	}
}

func TestSeedGuestDependenciesRefusesAnInvalidPreparedRosterBeforeWriting(t *testing.T) {
	plugin := filepath.Join(t.TempDir(), "plugin")
	manifest := filepath.Join(plugin, "package.json")
	writeGuestJSON(t, manifest, map[string]any{"peerDependencies": map[string]string{"other": "*"}})
	writeGuestJSON(t, filepath.Join(plugin, "node_modules", "other", "package.json"), map[string]string{"name": "other", "version": "9.0.0"})
	seed := filepath.Join(plugin, "installer", "guest-dependencies.json")
	if err := os.Mkdir(filepath.Dir(seed), 0o700); err != nil {
		t.Fatal(err)
	}
	for label, raw := range map[string]string{
		"invalid name":   `{"../elsewhere":"1.0.0"}`,
		"not a version":  `{"@guest/plugin":"file:../elsewhere"}`,
		"duplicate name": `{"other":"1.0.0","other":"2.0.0"}`,
		"absent object":  `null`,
	} {
		t.Run(label, func(t *testing.T) {
			if err := os.WriteFile(seed, []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(t.TempDir(), "guest")
			if _, err := seedGuestDependencies(t.Context(), config, plugin, manifest); err == nil {
				t.Fatal("an invalid installer roster was accepted")
			}
			if _, err := os.Stat(config); !os.IsNotExist(err) {
				t.Fatalf("invalid roster wrote a config: %v", err)
			}
		})
	}
}
