package integrations

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/manifest"
)

// The compiled manifests are byte copies of the shipped sources, each
// passes the registry's manifest check, names its catalogue entry and
// declares an agent section and host.
func TestShippedManifestsMatchTheCatalogue(t *testing.T) {
	sources := map[string]func() string{
		"claude": func() string {
			return privateInput(t, "..", "..", "..", "installer", "integrations", "claude", "panel-manifest.json")
		},
		"codex": func() string {
			return privateInput(t, "..", "..", "..", "installer", "integrations", "codex", "panel-manifest.json")
		},
		"opencode": func() string {
			return privateInput(t, "..", "..", "..", "adopters", "opencode", "connector", "panel-manifest.json")
		},
	}
	for _, e := range All() {
		compiled, ok := Manifest(e.Name)
		if !ok {
			t.Fatalf("%s has no manifest", e.Name)
		}
		source := sources[e.Name]()
		shipped, err := os.ReadFile(source)
		if err != nil || !bytes.Equal(shipped, compiled) {
			t.Fatalf("%s manifest differs from %s: %v", e.Name, source, err)
		}
		v, err := manifest.ParsePanelManifest(compiled, e.Name, nil)
		if err != nil || v.Name != e.Name || v.AgentHost == nil {
			t.Fatalf("%s manifest: %v", e.Name, err)
		}
	}
	shipped, err := os.ReadFile(privateInput(t, "..", "..", "..", "installer", "integrations", "integrations.json"))
	if err != nil || !bytes.Equal(shipped, document) {
		t.Fatalf("compiled catalogue differs from installer/integrations/integrations.json: %v", err)
	}
}

// A helper's label comes from the manifest beside it and must name that
// helper's own catalogue entry. A manifest naming another integration, or
// beside an image outside the catalogue, yields no label: the label grants
// nothing.
func TestHelperLabelComesFromTheManifestBesideIt(t *testing.T) {
	claude, _ := Manifest("claude")
	codex, _ := Manifest("codex")
	files := map[string][]byte{}
	read := func(path string) ([]byte, error) {
		if raw, ok := files[filepath.Base(path)]; ok {
			return raw, nil
		}
		return nil, fs.ErrNotExist
	}
	dir := filepath.Join("x", "agent-integrations")
	files["oa-claude-integration.panel-manifest.json"] = claude
	if got := helperLabel(filepath.Join(dir, "oa-claude-integration.exe"), "windows", read); got != "oa-claude-integration" {
		t.Fatalf("own manifest: label %q", got)
	}
	digest := strings.Repeat("ab", 32)
	if got := helperLabel(filepath.Join(dir, "oa-claude-integration-"+digest), "darwin", read); got != "oa-claude-integration-"+digest[:32] {
		t.Fatalf("versioned image: label %q", got)
	}

	files["oa-claude-integration.panel-manifest.json"] = codex
	if got := helperLabel(filepath.Join(dir, "oa-claude-integration.exe"), "windows", read); got != "" {
		t.Fatalf("mismatched manifest: label %q", got)
	}
	files["impostor.panel-manifest.json"] = claude
	if got := helperLabel(filepath.Join(dir, "impostor.exe"), "windows", read); got != "" {
		t.Fatalf("manifest beside an image outside the catalogue: label %q", got)
	}
	files["oa-claude-integration.panel-manifest.json"] = []byte(`{"name": "example"}`)
	if got := helperLabel(filepath.Join(dir, "oa-claude-integration.exe"), "windows", read); got != "" {
		t.Fatalf("name outside the catalogue: label %q", got)
	}

	delete(files, "oa-claude-integration.panel-manifest.json")
	if got := helperLabel(filepath.Join(dir, "oa-claude-integration.exe"), "windows", read); got != "oa-claude-integration" {
		t.Fatalf("helper published before manifests: label %q", got)
	}
	if got := helperLabel(filepath.Join(dir, "impostor.exe"), "windows", read); got != "" {
		t.Fatalf("impostor without manifest: label %q", got)
	}
}

// The label grants nothing, so a manifest beside the helper that OA cannot
// decode or read leaves the helper its file-name label with a log line
// (CLAUDE.md fail open). A manifest naming another integration still gives
// no label.
func TestHelperLabelSurvivesAnUnreadableManifest(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "oa-claude-integration.exe")
	manifestPath := filepath.Join(dir, ManifestFile("oa-claude-integration"))
	if err := os.WriteFile(manifestPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := HelperLabel(program, "windows"); got != "oa-claude-integration" {
		t.Fatalf("undecodable manifest: label %q", got)
	}
	if err := os.WriteFile(manifestPath, bytes.Repeat([]byte(" "), manifestLimit+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := HelperLabel(program, "windows"); got != "oa-claude-integration" {
		t.Fatalf("oversized manifest: label %q", got)
	}
	codex, _ := Manifest("codex")
	if err := os.WriteFile(manifestPath, codex, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := HelperLabel(program, "windows"); got != "" {
		t.Fatalf("manifest naming another integration: label %q", got)
	}
}

// Every helper an app's own package installs has a manifest that names the
// helper itself. It keeps its label, which waking a closed chat and handing an
// open chat to an updated helper need. The name of another helper gives none.
func TestHelperLabelOfAnAppsOwnPackage(t *testing.T) {
	for _, e := range All() {
		base := HelperBase(e, "windows")
		if base == "" {
			continue
		}
		dir := t.TempDir()
		program := filepath.Join(dir, base+".exe")
		write := func(name string) {
			raw := []byte(`{"name": "` + name + `", "panel": {"sections": [{"id": "assistant", "title": "Assistant", "kind": "agent"}]}}`)
			if err := os.WriteFile(filepath.Join(dir, ManifestFile(base)), raw, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		write(base)
		if got := HelperLabel(program, "windows"); got != base {
			t.Errorf("%s: label %q", base, got)
		}
		for _, other := range All() {
			if name := HelperBase(other, "windows"); name != "" && name != base {
				write(name)
				if got := HelperLabel(program, "windows"); got != "" {
					t.Errorf("%s with the manifest of %s: label %q", base, name, got)
				}
			}
		}
	}
}
