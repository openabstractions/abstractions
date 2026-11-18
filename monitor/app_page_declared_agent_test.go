package main

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// Claude's page is the shared app page filled from the Panel manifest its
// integration ships: the Panel holds no page, route or branch of its own for
// it, and /connections/claude leads to that page.
func TestClaudePageComesFromItsPanelManifest(t *testing.T) {
	raw, err := os.ReadFile(privateInput(t, "..", "adopters", "claude", "cmd", "oa-claude-integration", "panel-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := registrationwire.DecodePanelManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	rig := useSections(t)
	rig.operator.manifest = manifest
	apps := rig.p.setupApps.(*appPageDirectory)
	d := fwire.ApplicationDescriptor{Name: manifest.Name, Program: filepath.Join(t.TempDir(), "Claude", "oa-claude-integration.exe"), Title: "Claude"}
	apps.entries = append(apps.entries, fwire.ApplicationEntry{Descriptor: d, Scope: fwire.ScopeLocal})

	page := appPageGet(t, rig.p, "/app/"+manifest.Name+"?k="+appPageKey+"&platform=windows")
	if page.Code != http.StatusOK || strings.Count(page.Body.String(), appSectionsPlaceholder(manifest.Name)) != 1 {
		t.Fatalf("the app page answered %d without its sections' place", page.Code)
	}
	var arrived map[string]string
	if err := json.Unmarshal(appPageRead(t, rig.p, "/app/"+manifest.Name+"/sections").Body.Bytes(), &arrived); err != nil {
		t.Fatal(err)
	}
	for _, section := range manifest.Panel.Sections {
		if section.Kind == registrationwire.PanelSectionKindAgent {
			continue
		}
		if !strings.Contains(arrived["html"], `<section id="app-section-`+section.ID+`"`) {
			t.Errorf("the page lacks the declared section %s: %s", section.ID, arrived["html"])
		}
	}

	moved := appPageGet(t, rig.p, "/connections/claude?k="+appPageKey)
	if moved.Code != http.StatusSeeOther || moved.Header().Get("Location") != "/app/"+manifest.Name+"?k="+appPageKey {
		t.Fatalf("/connections/claude: %d %q", moved.Code, moved.Header().Get("Location"))
	}
	for _, old := range []string{"state", "connect", "disconnect", "project", "open", "cancel", "background", "update", "startup/read"} {
		call := appPagePost(t, rig.p, "/connections/claude/"+old, "{}")
		if call.Code != http.StatusGone || strings.TrimSpace(call.Body.String()) != connectionPageMovedSentence {
			t.Errorf("%s: %d %q", old, call.Code, call.Body.String())
		}
	}
}
