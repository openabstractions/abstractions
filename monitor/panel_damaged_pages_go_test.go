package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestEveryPanelPageSurvivesDamagedAnswers runs every registered Panel page
// script with good fake answers and then with each call it made damaged.
func TestEveryPanelPageSurvivesDamagedAnswers(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is unavailable")
	}
	panel := &servicePanel{}
	mux := http.NewServeMux()
	panel.claudeConnectionRoutes(mux, "fixture")
	panel.codexConnectionRoutes(mux, "fixture")
	path := writePanelPageManifest(t)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "panel_damaged_pages_test.js", path)
	out, err := cmd.CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasSuffix(line, ": ok") || strings.HasPrefix(line, "page ") {
			continue
		}
		t.Errorf("%s", line)
	}
	if err != nil {
		t.Fatalf("damaged page answers failed: %v", err)
	}
}

// writePanelPageManifest writes every registered Panel page with its script
// for panel_damaged_pages_test.js and returns the file's path.
func writePanelPageManifest(t *testing.T) string {
	t.Helper()
	pages := panelPages()
	ids := make([]string, 0, len(pages))
	for id := range pages {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	type page struct {
		ID       string `json:"id"`
		Fragment string `json:"fragment"`
	}
	manifest := struct {
		Pages []page `json:"pages"`
	}{}
	for _, id := range ids {
		fragment := pages[id]
		if !strings.Contains(fragment, "<script>") {
			t.Fatalf("page %s has no script registered for the damaged-answer test", id)
		}
		manifest.Pages = append(manifest.Pages, page{ID: id, Fragment: fragment})
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "pages.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
