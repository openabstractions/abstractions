package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstractions/mcp-gateway/nativecli"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

func readIntegrations(t *testing.T, p *servicePanel) map[string]setupIntegration {
	t.Helper()
	got := installHandlerFor(p.handler("setup-test-key"))("GET", "/setup/integrations", "")
	if got.Code != http.StatusOK {
		t.Fatalf("GET /setup/integrations: %d %s", got.Code, got.Body.String())
	}
	var view struct {
		Integrations []setupIntegration `json:"integrations"`
	}
	if err := json.Unmarshal(got.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	var order []string
	rows := map[string]setupIntegration{}
	for _, row := range view.Integrations {
		order = append(order, row.Title)
		rows[row.ID] = row
	}
	if !slices.IsSorted(order) {
		t.Fatalf("integrations out of title order: %v", order)
	}
	return rows
}

// integrationFixtureImage is an enrolled connector at the helper file the
// connection writers install.
type integrationFixtureImage struct{ program string }

func (i integrationFixtureImage) Program() string             { return i.program }
func (i integrationFixtureImage) FileKey() string             { return "fixture" }
func (i integrationFixtureImage) Check(context.Context) error { return nil }
func (i integrationFixtureImage) Close() error                { return nil }

// helperProgram is the connector file the agent-integrations installer
// writes for party on this platform.
func helperProgram(party setup.AgentParty) string {
	leaf := nativecli.AgentApplicationForParty(string(party))
	if runtime.GOOS == "windows" {
		leaf += ".exe"
	} else if runtime.GOOS == "darwin" {
		leaf += "-" + strings.Repeat("ab", 32)
	}
	return filepath.Join(os.TempDir(), "agent-integrations", leaf)
}

func stubEnrolled(t *testing.T, enrolled ...setup.AgentParty) {
	t.Helper()
	old := integrationEnrolledImage
	t.Cleanup(func() { integrationEnrolledImage = old })
	integrationEnrolledImage = func(_ context.Context, party setup.AgentParty) (claudePanelImage, bool) {
		for _, e := range enrolled {
			if e == party {
				return integrationFixtureImage{helperProgram(party)}, true
			}
		}
		return nil, false
	}
}

// Catalog and Apps read every integration from the same list, through the
// served routes: the desktop app from the program it declares and its
// enrollment, Claude and Codex from presence and enrollment. Each row names
// the flow its button runs. An agent its own installer installs has no row
// until it is on this computer.
func TestSetupIntegrationsListEveryIntegrationInEachState(t *testing.T) {
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	stubEnrolled(t)

	rows := readIntegrations(t, p)
	if row, listed := rows["opencode"]; listed {
		t.Fatalf("an agent its own installer installs, before it is installed: %+v", row)
	}
	for id, want := range map[string]setupIntegration{
		"claude": {Title: "Claude Code", State: "get", Page: "/connections/claude", Download: "https://claude.com/download"},
		"codex":  {Title: "Codex", State: "get", Page: "/connections/codex", Download: "https://chatgpt.com/download/"},
	} {
		got := rows[id]
		if got.Title != want.Title || got.State != want.State || got.Page != want.Page || got.Download != want.Download || got.Caption == "" || got.Connected || got.Open != "" {
			t.Errorf("%s on a fresh computer: %+v", id, got)
		}
	}

	declareTestDesktopApp(t, setup.OpenCode)
	desktopProgramPresent = func(setup.OfficialProgram) bool { return true }
	integrationAgentPresent = func(_ context.Context, party string) bool { return party == "claude" || party == "codex" }
	rows = readIntegrations(t, p)
	if rows["opencode"].State != "connect" || !rows["opencode"].Installed {
		t.Fatalf("installed, not connected: %+v", rows["opencode"])
	}
	for _, id := range []string{"claude", "codex"} {
		if row := rows[id]; row.State != "connect" || !row.Installed || row.Connected {
			t.Errorf("installed, not connected: %+v", row)
		}
	}

	integrationAgentPresent = func(context.Context, string) bool { return false }
	stubEnrolled(t, setup.AgentOpenCode, setup.AgentClaude, setup.AgentCodex)
	rows = readIntegrations(t, p)
	for _, id := range []string{"opencode", "claude", "codex"} {
		if got := rows[id]; got.State != "manage" || !got.Installed || !got.Connected {
			t.Errorf("connected %s: %+v", id, got)
		}
	}

	// The Catalog's overview carries the same list.
	overview := readOverview(t, p)
	if len(overview.Integrations) != 3 || overview.Integrations[0].ID != "claude" || overview.Integrations[2].ID != "opencode" || overview.Integrations[2].State != "manage" {
		t.Fatalf("overview integrations: %+v", overview.Integrations)
	}
}

// The names each integration's writers register reach both pages: Apps shows
// one row per connected integration and none of its registered entries
// beside it, and Catalog one row per integration
// (integrations_names_page_test.js).
func TestIntegrationWriterNamesShowEachAppOnce(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel pages")
	}
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	stubEnrolled(t, setup.AgentOpenCode, setup.AgentClaude, setup.AgentCodex)
	declareTestDesktopApp(t, setup.OpenCode)
	desktopProgramPresent = func(setup.OfficialProgram) bool { return true }
	got := installHandlerFor(p.handler("setup-test-key"))("GET", "/setup/integrations", "")
	if got.Code != http.StatusOK {
		t.Fatalf("GET /setup/integrations: %d %s", got.Code, got.Body.String())
	}
	// The names the writers register: agentConnectionSetup's
	// agentImageApplication for each enrolled connector, and the installed
	// OpenCode manifest's party name.
	registered := []map[string]string{{"name": string(installedConnection().party), "title": "OpenCode"}}
	for _, party := range []setup.AgentParty{setup.AgentOpenCode, setup.AgentClaude, setup.AgentCodex} {
		base := nativecli.AgentApplicationForParty(string(party))
		registered = append(registered, map[string]string{"name": agentImageApplication(integrationFixtureImage{helperProgram(party)}, base), "title": appPageTitleForParty(party)})
	}
	registered = append(registered, map[string]string{"name": "notes", "title": "Notes"})
	fixture := map[string]any{"integrations": json.RawMessage(got.Body.Bytes()), "registered": registered}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "names.json")
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, node, "integrations_names_page_test.js", file).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}

// appPageTitleForParty is the title a registered connector reads under.
func appPageTitleForParty(party setup.AgentParty) string {
	title, _ := nativecli.AgentTitle(nativecli.AgentApplicationForParty(string(party)))
	return title
}

// Both pages render all four integrations in each state in one row shape
// (integrations_page_test.js).
func TestCatalogAndAppsRenderEveryIntegration(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel pages")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if output, err := exec.CommandContext(ctx, node, "integrations_page_test.js").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, output)
	}
}

// TestIntegrationRenderFixtures writes the Catalog and Apps documents with a
// fixture.js beside them that answers the pages' reads, for screenshots
// (OA_INTEGRATIONS_FIXTURE_OUTPUT names the folder; serve it with
// monitor/static under static/).
func TestIntegrationRenderFixtures(t *testing.T) {
	out := os.Getenv("OA_INTEGRATIONS_FIXTURE_OUTPUT")
	if out == "" {
		t.Skip("inert screenshot output is opt-in")
	}
	for name, page := range map[string]struct{ active, title, markup string }{
		"setup.html": {"setup", "Catalog", setupPage},
		"apps.html":  {"status", "Apps", servicePage},
	} {
		r := httptest.NewRequest("GET", "http://127.0.0.1/?platform=windows", nil)
		doc := panelPage(r, "fixture", page.active, page.title, page.markup)
		doc = strings.Replace(doc, "<head>", `<head><script src="fixture.js"></script>`, 1)
		if err := os.WriteFile(filepath.Join(out, name), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// An agent never connected on this account reads Get or Connect with no
// attention. A failure of OpenAbstractions' own helper still reads Needs
// attention (preview .7 upgrade from 0.8.1).
func TestSetupIntegrationsNeverConnectedAgentNeedsNoAttention(t *testing.T) {
	stubOverviewMachine(t)
	oldIsolated := agentHomeIsolated
	agentHomeIsolated = func() bool { return false }
	old := integrationEnrolledImage
	t.Cleanup(func() {
		agentHomeIsolated, integrationEnrolledImage = oldIsolated, old
		agentReadBlocked.Delete("claude")
		agentReadBlocked.Delete("codex")
	})
	absent := fmt.Errorf("%w: %w", setup.ErrAgentNotConnected, os.ErrNotExist)
	integrationEnrolledImage = func(ctx context.Context, party setup.AgentParty) (claudePanelImage, bool) {
		switch party {
		case setup.AgentClaude:
			noteIntegrationReadFailure(ctx, party, absent)
		case setup.AgentCodex:
			noteIntegrationReadFailure(ctx, party, os.ErrNotExist)
		}
		return nil, false
	}
	agentReadBlocked.Store("claude", "OpenAbstractions is missing its connection helper.")
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	rows := readIntegrations(t, &servicePanel{setupJournal: &journal})
	if row := rows["claude"]; row.Attention != "" || row.State != "get" {
		t.Fatalf("never connected Claude: %+v", row)
	}
	if row := rows["codex"]; row.Attention != "OpenAbstractions is missing its connection helper." {
		t.Fatalf("missing helper: %+v", row)
	}
}

// declareTestDesktopApp has app declare an official program for this test's
// Setup reads, as its kept Panel manifest's agent_host would.
func declareTestDesktopApp(t *testing.T, app setup.AppID) setup.OfficialProgram {
	t.Helper()
	saved := setupDeclaredHosts
	t.Cleanup(func() { setupDeclaredHosts = saved })
	host := setup.OfficialProgram{LocalAppData: "Programs/" + string(app) + "/" + string(app) + ".exe",
		Signer: "authenticode-dn-sha256:" + strings.Repeat("0", 64), UninstallKey: string(app) + "-uninstall"}
	setupDeclaredHosts = func(context.Context, setup.Catalog) map[setup.AppID]setup.OfficialProgram {
		return map[setup.AppID]setup.OfficialProgram{app: host}
	}
	return host
}
