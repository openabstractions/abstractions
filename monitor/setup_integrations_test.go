package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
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

// stubAppStates has the runtime answer rows as this test's app states.
func stubAppStates(t *testing.T, rows ...applications.ApplicationConnection) {
	t.Helper()
	saved := appStates
	t.Cleanup(func() { appStates = saved })
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) { return rows, nil }
}

// connectedHelpers are the runtime's rows of every helper, connected.
func connectedHelpers() []applications.ApplicationConnection {
	var rows []applications.ApplicationConnection
	for _, base := range integrations.Helpers() {
		rows = append(rows, applications.ApplicationConnection{Application: base, Title: base, State: applications.ConnectionStateConnected})
	}
	return rows
}

// Catalog and Apps read every integration from the same list, through the
// served routes: presence from the declared agent host, and the connection
// from the runtime's states. Each row names
// the flow its button runs. An agent its own installer installs has no row
// until it is on this PC.
func TestSetupIntegrationsListEveryIntegrationInEachState(t *testing.T) {
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}

	rows := readIntegrations(t, p)
	if row, listed := rows["opencode"]; listed {
		t.Fatalf("an agent its own installer installs, before it is installed: %+v", row)
	}
	for id, want := range map[string]setupIntegration{
		"claude": {Title: "Claude", State: "get", Page: "/connections/claude", Download: "https://claude.com/download"},
		"codex":  {Title: "Codex", State: "get", Page: "/connections/codex", Download: "https://chatgpt.com/download/"},
	} {
		got := rows[id]
		if got.Title != want.Title || got.State != want.State || got.Page != want.Page || got.Download != want.Download || got.Caption == "" || got.Connected || got.Open != "" {
			t.Errorf("%s on a fresh computer: %+v", id, got)
		}
	}

	integrationAgentPresent = func(context.Context, string) bool { return true }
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
	stubAppStates(t, connectedHelpers()...)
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

// The names each integration's writers register reach Catalog as one row per
// integration (integrations_names_page_test.js).
func TestIntegrationWriterNamesShowEachAppOnce(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required for the Panel pages")
	}
	stubOverviewMachine(t)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	stubAppStates(t, connectedHelpers()...)
	got := installHandlerFor(p.handler("setup-test-key"))("GET", "/setup/integrations", "")
	if got.Code != http.StatusOK {
		t.Fatalf("GET /setup/integrations: %d %s", got.Code, got.Body.String())
	}
	// The names the writers register: each helper's name, and the installed
	// OpenCode manifest's party name.
	registered := []map[string]string{{"name": string(installedConnection().party), "title": "OpenCode"}}
	for _, party := range []setup.AgentParty{setup.AgentParty("opencode"), setup.AgentParty("claude"), setup.AgentParty("codex")} {
		registered = append(registered, map[string]string{"name": integrations.HelperOf(string(party)), "title": appPageTitleForParty(party)})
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
	title, _ := integrations.TitleOf(integrations.HelperOf(string(party)))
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
		"setup.html": {"setup", "Open Catalog", setupPage},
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

// Each agent's row says what the runtime's check of the app's own settings
// says, and nothing of the Panel's own reads. A failure the helper reported
// reads Needs attention with the helper's own sentence, also where the
// Panel finds no enrolled connector of its own (an isolated runtime, a
// connector folder it cannot read). A connection the runtime has not checked
// yet reads not connected, and the app's own row then says Connecting.
func TestTheAgentRowSaysWhatTheRuntimesCheckSays(t *testing.T) {
	stubOverviewMachine(t)
	integrationAgentPresent = func(context.Context, string) bool { return true }
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	detail := "Claude Code's settings block OpenAbstractions' messages (mcp__openabstractions). Remove that rule in Claude Code to receive messages here."
	for _, state := range []applications.ApplicationConnection{
		{State: applications.ConnectionStateConnected},
		{State: applications.ConnectionStateFailed, Reason: detail},
		{State: applications.ConnectionStateCouldntCheck, Reason: "Its OpenAbstractions helper did not answer."},
		{State: applications.ConnectionStateNeedsRestart},
		{State: applications.ConnectionStateConnecting},
		{State: applications.ConnectionStateTurnedOff},
		{State: applications.ConnectionStateNotTurnedOn},
		{State: applications.ConnectionStateAppMissing},
	} {
		var states []applications.ApplicationConnection
		for _, base := range integrations.Helpers() {
			row := state
			row.Application, row.Title = base, base
			states = append(states, row)
		}
		stubAppStates(t, states...)
		rows := readIntegrations(t, p)
		for _, base := range integrations.Helpers() {
			party := integrations.NameOf(base)
			row, listed := rows[party]
			want := state
			want.Application, want.Title = base, base
			line, _, _ := appWords(want)
			switch state.State {
			case applications.ConnectionStateConnected:
				if !row.Connected || row.State != "manage" || row.Attention != "" {
					t.Errorf("%s %s: %+v", party, state.State, row)
				}
			case applications.ConnectionStateFailed, applications.ConnectionStateCouldntCheck, applications.ConnectionStateNeedsRestart:
				if row.Connected || row.State != "connect" || row.Attention != line {
					t.Errorf("%s %s: %+v, want attention %q", party, state.State, row, line)
				}
			case applications.ConnectionStateAppMissing:
				if listed && (row.Connected || row.Installed || row.Attention != "") {
					t.Errorf("%s %s: %+v", party, state.State, row)
				}
			default:
				if row.Connected || row.State != "connect" || row.Attention != "" {
					t.Errorf("%s %s: %+v", party, state.State, row)
				}
			}
		}
	}
	if line, _, _ := appWords(applications.ApplicationConnection{State: applications.ConnectionStateFailed, Reason: detail}); line != detail {
		t.Fatalf("a failed check reads %q in place of the helper's sentence", line)
	}
}

// After a factory reset an app's settings still start an earlier helper but
// no enrollment exists, and the runtime reads the app as not turned on: each
// installed agent's row offers Connect, with no Needs attention.
func TestSetupIntegrationsOldEntryWithoutEnrollmentOffersConnect(t *testing.T) {
	stubOverviewMachine(t)
	integrationAgentPresent = func(context.Context, string) bool { return true }
	parties := map[string]bool{}
	var states []applications.ApplicationConnection
	for _, base := range integrations.Helpers() {
		parties[integrations.NameOf(base)] = true
		states = append(states, applications.ApplicationConnection{Application: base, Title: base, State: applications.ConnectionStateNotTurnedOn})
	}
	stubAppStates(t, states...)
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	rows := readIntegrations(t, &servicePanel{setupJournal: &journal})
	for party := range parties {
		if row := rows[party]; row.Connected || row.State != "connect" || row.Attention != "" {
			t.Errorf("%s with an old entry and no enrollment: %+v", party, row)
		}
	}
}

// Each Apps row of a connected integration follows the runtime's state of
// the app it registers, in the Apps page's own words.
func TestSetupIntegrationsFollowTheRuntimesConnection(t *testing.T) {
	stubOverviewMachine(t)
	failed := applications.ApplicationConnection{Application: "oa-claude-integration", Title: "Claude Code", State: applications.ConnectionStateFailed, Reason: "Claude Code's settings start another program."}
	off := applications.ApplicationConnection{Application: "oa-codex-integration", Title: "Codex", State: applications.ConnectionStateTurnedOff}
	connected := applications.ApplicationConnection{Application: "oa-opencode-integration", Title: "OpenCode", State: applications.ConnectionStateConnected}
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return []applications.ApplicationConnection{failed, off, connected}, nil
	}
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	rows := readIntegrations(t, &servicePanel{setupJournal: &journal})
	for _, state := range []applications.ApplicationConnection{failed, off, connected} {
		// Each state names the app the integration registers.
		row := rows[strings.TrimSuffix(strings.TrimPrefix(state.Application, "oa-"), "-integration")]
		line, _, _ := appWords(state)
		switch state.State {
		case applications.ConnectionStateConnected:
			if !row.Connected || row.State != "manage" || row.Attention != "" {
				t.Errorf("connected %s: %+v", state.Application, row)
			}
		case applications.ConnectionStateTurnedOff:
			if row.Connected || row.State != "connect" || row.Attention != "" {
				t.Errorf("turned-off %s: %+v", state.Application, row)
			}
		default:
			if row.Connected || row.State != "connect" || row.Attention != line {
				t.Errorf("failed %s: %+v, want attention %q", state.Application, row, line)
			}
		}
	}
}

// OpenCode connected by an installer holds no enrolled connector, and this
// build carries no integration package: OpenCode Desktop registers under its
// party name, the Connection package under its helper name. The runtime finds
// the registered app connected, so the Apps and Catalog rows read connected
// and the Setup row's package sentence gives way to that state.
func TestSetupIntegrationsInstallerConnectedOpenCodeReadsConnected(t *testing.T) {
	stubOverviewMachine(t)
	saved := appStates
	t.Cleanup(func() { appStates = saved })
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	for _, name := range []string{string(installedConnection().party), integrations.HelperOf("opencode")} {
		state := applications.ConnectionStateConnected
		appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
			return []applications.ApplicationConnection{{Application: name, Title: "OpenCode", State: state}}, nil
		}
		if row := readIntegrations(t, p)["opencode"]; !row.Connected || row.State != "manage" {
			t.Fatalf("OpenCode connected as %s on Apps: %+v", name, row)
		}
		state = applications.ConnectionStateTurnedOff
		if row := readIntegrations(t, p)["opencode"]; row.Connected {
			t.Fatalf("turned-off %s on Apps reads connected: %+v", name, row)
		}
	}
}

// When the runtime does not answer, an installed agent's row reads that it
// could not be checked, never Not connected; and among an integration's
// registered apps a state that needs attention speaks over a connected one.
func TestAnUnansweredRuntimeReadsCouldntCheck(t *testing.T) {
	stubOverviewMachine(t)
	integrationAgentPresent = func(context.Context, string) bool { return true }
	journal := setup.Journal{Path: filepath.Join(t.TempDir(), "plan.json")}
	p := &servicePanel{setupJournal: &journal}
	saved := appStates
	t.Cleanup(func() { appStates = saved })
	appStates = func(context.Context) ([]applications.ApplicationConnection, error) {
		return nil, errors.New("the runtime did not answer")
	}
	for party, row := range readIntegrations(t, p) {
		want := "Couldn't check " + row.Title + " just now."
		if row.Connected || row.Attention != want {
			t.Errorf("%s: %+v, want attention %q", party, row, want)
		}
	}
	base := integrations.Helpers()[0]
	if state, _ := integrationState([]applications.ApplicationConnection{
		{Application: base, State: applications.ConnectionStateConnected},
		{Application: base + "-2", State: applications.ConnectionStateNeedsRestart},
	}); state.State != applications.ConnectionStateNeedsRestart {
		t.Errorf("a connected state speaks over one that needs attention: %+v", state)
	}
}
