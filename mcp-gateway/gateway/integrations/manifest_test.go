package integrations

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// Each integration ships one Panel manifest in its adapter's manifest
// folder. It decodes, names the helper the catalogue pairs with the entry and
// declares an agent host; the core keeps no copy.
func TestEachIntegrationShipsItsOwnManifest(t *testing.T) {
	manifests := map[string]func() string{
		"claude": func() string {
			return privateInput(t, "..", "..", "..", "adopters", "claude", "manifest", "panel-manifest.json")
		},
		"codex": func() string {
			return privateInput(t, "..", "..", "..", "adopters", "codex", "manifest", "panel-manifest.json")
		},
		"opencode": func() string {
			return privateInput(t, "..", "..", "..", "adopters", "opencode", "integration", "manifest", "panel-manifest.json")
		},
	}
	for _, e := range All() {
		raw, err := os.ReadFile(manifests[e.Name]())
		if err != nil {
			t.Fatalf("%s: %v", e.Name, err)
		}
		v, err := registration.DecodePanelManifest(raw)
		if err != nil || v.Name != HelperBase(e, "windows") || v.AgentHost == nil || len(v.AgentHost.Programs) == 0 {
			t.Fatalf("%s manifest: %v", e.Name, err)
		}
	}
	shipped, err := os.ReadFile(privateInput(t, "..", "..", "..", "installer", "integrations", "integrations.json"))
	if err != nil || !bytes.Equal(shipped, document) {
		t.Fatalf("compiled catalogue differs from installer/integrations/integrations.json: %v", err)
	}
}

// InstalledManifest reads the manifest beside an installed helper image, and
// a helper without one reads as missing.
func TestInstalledManifestReadsBesideTheHelper(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, HelperImage(Integration{Application: "oa-codex-integration"}, runtime.GOOS))
	if _, err := InstalledManifest(program); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing manifest: %v", err)
	}
	want := testManifest("oa-codex-integration")
	if err := os.WriteFile(filepath.Join(dir, "oa-codex-integration"+ManifestSuffix), want, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := InstalledManifest(program); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("installed manifest: %q %v", got, err)
	}
}

// testManifest is a Panel manifest naming name, as a helper's package
// installs it.
func testManifest(name string) []byte { return []byte(`{"name":"` + name + `"}`) }

// A helper's label comes from the manifest beside it and must name that
// helper's own catalogue entry. A manifest naming another integration, or
// beside an image outside the catalogue, yields no label: the label grants
// nothing.
func TestHelperLabelComesFromTheManifestBesideIt(t *testing.T) {
	claude := testManifest("claude")
	codex := testManifest("codex")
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
	codex := testManifest("codex")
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
