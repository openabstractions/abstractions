package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeResourcesMatchCanonicalSources(t *testing.T) {
	panelDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	_, monitorDir, err := layout(panelDir)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(monitorDir, "panel-application.json"))
	if err != nil || !bytes.Equal(manifest, nativeManifest()) {
		t.Fatalf("native manifest freshness: %v", err)
	}
	want := map[string]bool{}
	for _, name := range nativeSDKFiles {
		want[filepath.FromSlash(name)] = true
		source, err := os.ReadFile(filepath.Join(filepath.Dir(monitorDir), "openabstractions-flat", filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		copied, err := os.ReadFile(filepath.Join(monitorDir, "static/native-sdk", filepath.FromSlash(name)))
		if err != nil || !bytes.Equal(source, copied) {
			t.Fatalf("canonical SDK bytes differ: %s: %v", name, err)
		}
	}
	root := filepath.Join(monitorDir, "static/native-sdk")
	err = filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 || !want[rel] {
			t.Fatalf("unselected native SDK resource %s", rel)
		}
		delete(want, rel)
		return nil
	})
	if err != nil || len(want) != 0 {
		t.Fatalf("native SDK resource closure: %v, missing %v", err, want)
	}
	current, err := os.ReadFile(filepath.Join(monitorDir, "panel.rc"))
	if err != nil {
		t.Fatal(err)
	}
	rc, err := resourceScript(panelResourceTestVersion(t, current))
	if err != nil || !bytes.Equal(current, rc) {
		t.Fatalf("native resource script freshness: %v", err)
	}
	for _, label := range []string{`"FileDescription",  "OpenAbstractions Panel"`, `"ProductName",      "OpenAbstractions Panel"`, `"OriginalFilename", "Abstraction Panel.exe"`} {
		if !strings.Contains(string(rc), label) {
			t.Fatalf("native display name or executable identity missing: %s", label)
		}
	}
}

func TestResourceLayout(t *testing.T) {
	panel := filepath.Join(t.TempDir(), "monitor")
	if err := os.Mkdir(panel, 0755); err != nil {
		t.Fatal(err)
	}
	trimmed := filepath.Join("github.com", "openabstractions", "abstractions", "monitor", "icon", "gen", "main.go")
	icon, selected, err := resourceLayout(panel, trimmed)
	if err != nil || selected != panel || icon != filepath.Join(panel, "icon") {
		t.Fatalf("explicit source with trimmed caller: %s %s %v", icon, selected, err)
	}
	_, fallback, err := resourceLayout("", filepath.Join(panel, "icon", "gen", "main.go"))
	if err != nil || fallback != panel {
		t.Fatalf("untrimmed source compatibility: %s %v", fallback, err)
	}
	for _, source := range []string{"", "relative-panel", filepath.Join(panel, "missing")} {
		_, _, err := resourceLayout(source, trimmed)
		if err == nil || !strings.Contains(err.Error(), "-panel-dir") {
			t.Fatalf("invalid source must refuse with explicit-source guidance: %q: %v", source, err)
		}
	}
	entries, err := os.ReadDir(panel)
	if err != nil || len(entries) != 0 {
		t.Fatalf("layout admission wrote resources: %v %v", entries, err)
	}
}

// An integration helper's resource script carries the ProductName identity
// reads, taken from its application manifest's title, and its file name.
func TestIntegrationScriptNamesTheHelpersProduct(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "oa-example-integration")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, m := range integrationManifestFiles {
		if err := os.WriteFile(filepath.Join(dir, m.file), []byte(`{"title":"Example integration"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rc, err := integrationManifestRC(dir, "0.9.1", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"ProductName",      "Example integration"`, `"OriginalFilename", "oa-example-integration.exe"`} {
		if !strings.Contains(rc, want) {
			t.Fatalf("resource script lacks %s:\n%s", want, rc)
		}
	}
}

// The agent release object holds the agent release document and the
// program's VERSIONINFO in one resource script, so the Go linker sees one
// .rsrc section.
func TestAgentReleaseRecipeCarriesTheProgramsVersion(t *testing.T) {
	info, err := versionInfoRC("0.9.1", resourceIdentity{description: "openabstractions-mcp", internal: "openabstractions-mcp",
		original: "openabstractions-mcp.exe", product: "OpenAbstractions"})
	if err != nil {
		t.Fatal(err)
	}
	recipe := nativeDataRecipe("OA_AGENT_RELEASE", t.TempDir(), "", info)
	for _, want := range []string{`OA_AGENT_RELEASE RCDATA "agent-release.json"`, `"ProductName",      "OpenAbstractions"`,
		`"OriginalFilename", "openabstractions-mcp.exe"`} {
		if !strings.Contains(recipe, want) {
			t.Fatalf("recipe lacks %s:\n%s", want, recipe)
		}
	}
}

// A manifest title that would close the RC string and start a directive is
// refused before the resource compiler reads it.
func TestIntegrationScriptRefusesATitleThatLeavesItsString(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "oa-example-integration")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	title := `{"title":"Example\"\r\nEND\r\nEND\r\n2 RCDATA \"C:/secret.txt\"\r\n"}`
	for _, m := range integrationManifestFiles {
		if err := os.WriteFile(filepath.Join(dir, m.file), []byte(title), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if rc, err := integrationManifestRC(dir, "0.9.1", ""); err == nil {
		t.Fatalf("an injecting title compiled:\n%s", rc)
	}
}
