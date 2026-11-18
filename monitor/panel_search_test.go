package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The sidebar's Find a setting box finds the app rows the pages draw from
// data, beside page names and section headings. The Apps page, the
// /setup/integrations reply and the /apps/rows reply come from the served
// routes with OpenCode connected; panel_search_page_test.js types into the rendered
// search box and opens each hit (owner, 0.8.1: an app name found nothing).
func TestPanelSearchFindsAppRows(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel pages")
	}
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	stubAppStates(t, applications.ApplicationConnection{Application: "oa-opencode-integration", Title: "OpenCode", State: applications.ConnectionStateConnected})
	serve := installHandlerFor(p.handler("setup-test-key"))
	page := serve("GET", "/?k=setup-test-key", "")
	if page.Code != http.StatusOK {
		t.Fatalf("GET /: %d %s", page.Code, page.Body.String())
	}
	integrations := serve("GET", "/setup/integrations", "")
	if integrations.Code != http.StatusOK {
		t.Fatalf("GET /setup/integrations: %d %s", integrations.Code, integrations.Body.String())
	}
	rows := serve("GET", "/apps/rows", "")
	if rows.Code != http.StatusOK {
		t.Fatalf("GET /apps/rows: %d %s", rows.Code, rows.Body.String())
	}
	raw, err := json.Marshal(map[string]any{"page": page.Body.String(), "integrations": json.RawMessage(integrations.Body.Bytes()), "rows": json.RawMessage(rows.Body.Bytes())})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "search.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, node, "panel_search_page_test.js", file).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}
