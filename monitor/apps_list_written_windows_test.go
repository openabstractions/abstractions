package main

import (
	"context"
	"encoding/json"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// The list the release writes from the package tables, placed where Setup
// installs it beside a Panel in the install root's tools folder, reads into
// one Add more row per entry, with no button while nothing is released.
func TestAppsRowsReadTheWrittenListBesideTheInstalledPanel(t *testing.T) {
	own(t)
	root := t.TempDir()
	exe := filepath.Join(root, "OpenAbstractions", "tools", "Abstraction Panel.exe")
	listPath := appCatalogFor(exe)
	if want := filepath.Join(root, "OpenAbstractions", "catalog", releases.InstalledTableName); listPath != want {
		t.Fatalf("the Panel reads %s, Setup installs %s", listPath, want)
	}
	python, err := exec.LookPath("py")
	if err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(python, "-3.12", "-B", privateInput(t, "..", "installer", "apps", "catalog_list.py"),
		"--version", "0.9.1-preview.20261223.1", "--out", listPath).CombinedOutput()
	if err != nil {
		t.Fatalf("the writer failed: %v\n%s", err, output)
	}
	raw, err := os.ReadFile(listPath)
	if err != nil {
		t.Fatal(err)
	}
	written, ok := releasesCatalog(raw)
	if !ok {
		t.Fatalf("written table carries no list: %s", raw)
	}
	savedPath, savedStates := appCatalogPath, appStates
	t.Cleanup(func() { appCatalogPath, appStates = savedPath, savedStates })
	appCatalogPath = func() (string, error) { return appCatalogFor(exe), nil }
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return nil, nil }
	r := downloadsRequest(t, (&servicePanel{}).handler("test-key"), "GET", "/apps/rows", "")
	var page appsRowsPage
	if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &page) != nil {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	// An entry with nothing to install yet leaves Add more.
	if page.Unread || len(page.More) != 0 {
		t.Fatalf("unread %v, %d rows for %d entries that are not released yet", page.Unread, len(page.More), len(written.Entries))
	}
	titles := map[string]bool{}
	for _, e := range written.Entries {
		titles[e.Title] = true
	}
	for _, title := range []string{"Claude", "Codex", "OpenCode", "ComfyUI", "Lemonade Image", "Diffusers Image"} {
		if !titles[title] {
			t.Errorf("the written list has no entry for %s", title)
		}
	}
}
