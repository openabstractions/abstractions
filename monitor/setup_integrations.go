package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// An integration is an agent OpenAbstractions connects: each agent of the
// connector roster (nativecli.AgentApplicationBases). Catalog lists every one
// it can offer and Apps lists the ones on this PC and connected, each
// as one row of the same shape: name, caption and a state button. Each
// button runs the flow its integration already has: the declared desktop
// app's integration package step, the agent connection pages, and the
// publisher's download page where OpenAbstractions installs nothing itself.
// An agent with no download page here is installed by its own installer
// and has a row once it is on this PC (ruling 2026-11-28
// adopters-declared-only 1.6).
type setupIntegration struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Caption string `json:"caption"`
	// State names the button: "get" when it is not on this PC,
	// "connect" when it is and is not connected, "open" when connected and
	// OpenAbstractions can open it, else "manage".
	State     string `json:"state"`
	Installed bool   `json:"installed"`
	Connected bool   `json:"connected"`
	// Page is the Panel page that connects and manages the integration.
	Page string `json:"page"`
	// Download is the publisher's download page, the Get fallback for a
	// program OpenAbstractions does not install itself.
	Download string `json:"download,omitempty"`
	// Open is the Panel route that opens the app, for "open".
	Open string `json:"open,omitempty"`
	// Registrations are the application names the integration's writers
	// register; Apps shows the integration's row in their place.
	Registrations []string `json:"registrations"`
	// Attention is the one sentence that says why an agent that is not
	// connected needs attention: the last failure its connection page met,
	// or OpenAbstractions' own setup that stops connecting it. The row then
	// reads Needs attention in place of Not connected.
	Attention string `json:"attention,omitempty"`
}

// integrationAgentPresent reports whether the party's agent program is on
// this PC, from the agent_host its list entry copies from the
// integration's Panel manifest. An unread list or an entry without one
// finds nothing and writes one log line.
var integrationAgentPresent = func(ctx context.Context, party string) bool {
	list, _, err := readAppCatalog()
	if err != nil {
		slog.Warn("integrations: the list of apps is not read; {app} shows as not found: {cause}", "component", "setup", "app", party, "cause", err)
		return false
	}
	for _, e := range list.Entries {
		if e.Application == party && e.AgentHost != nil {
			return nativecli.AgentHostPresent(ctx, party, e.AgentHost.declaration())
		}
	}
	slog.Info("integrations: the list of apps has no agent_host for {app}; it shows as not found", "component", "setup", "app", party)
	return false
}

// setupIntegrations lists the roster agents' integrations in title order.
// An app's own integration is the sections its Panel manifest declares. Each
// row's connection is the runtime's answer for the apps the integration
// registers: the runtime asks each helper whether its app's own settings
// start it and keeps the answer (ruling 2026-12-19 apps-and-catalog A, I1).
// Runtime states that do not read leave every installed agent's row reading
// that it could not be checked, with one log line.
func setupIntegrations(ctx context.Context) []setupIntegration {
	var rows []setupIntegration
	states, err := appStates(ctx)
	if err != nil && ctx.Err() == nil {
		slog.Warn("integrations: the runtime's app states are unread; the rows read couldn't check: {cause}", "component", "setup", "cause", err)
	}
	for _, base := range integrations.Helpers() {
		row := agentIntegration(ctx, setup.AgentParty(integrations.NameOf(base)), states)
		if err != nil && row.Installed && !row.Connected && row.Attention == "" {
			row.Attention, _, _ = appWords(applications.ApplicationConnection{Title: row.Title, State: applications.ConnectionStateCouldntCheck})
		}
		if row.Installed || row.Connected || row.Download != "" {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b setupIntegration) int { return strings.Compare(a.Title, b.Title) })
	return rows
}

// agentIntegration is an agent's row, drawn from the runtime's states of the
// apps its writers register: the helper under its base name or a versioned
// name of that base, and the installed desktop app's manifest under the
// party's name (holdInstalledConnectionHost refuses any other).
func agentIntegration(ctx context.Context, party setup.AgentParty, states []applications.ApplicationConnection) setupIntegration {
	base := integrations.HelperOf(string(party))
	row := setupIntegration{ID: string(party), Title: product.AgentConnectionTitle(string(party)), Caption: "Coding assistant", Page: "/connections/" + string(party),
		Registrations: []string{base}}
	self := party == installedConnection().party
	if self {
		row.Registrations = append(row.Registrations, string(party))
	}
	var helper, host []applications.ApplicationConnection
	for _, state := range states {
		switch {
		case integrations.Family(state.Application) == base:
			helper = append(helper, state)
			if !slices.Contains(row.Registrations, state.Application) {
				row.Registrations = append(row.Registrations, state.Application)
			}
		case self && state.Application == string(party):
			host = append(host, state)
		}
	}
	// The publisher's download page from the integration catalogue: the
	// Panel finds the vendor program and leaves installing it to the
	// publisher.
	if e, ok := integrations.Named(string(party)); ok {
		row.Download = e.Download
	}
	// The helper answers whether its app's settings start it; a host that
	// registered itself answers only while no helper is registered.
	known := helper
	if len(known) == 0 {
		known = host
	}
	if state, ok := integrationState(known); ok {
		followConnection(&row, state)
	} else {
		row.Installed = integrationAgentPresent(ctx, string(party))
	}
	switch {
	case row.Connected:
		row.State = "manage"
	case !row.Installed && row.Download != "":
		row.State = "get"
	default:
		row.State = "connect"
	}
	return row
}

// integrationState is the state that speaks for an integration's registered
// apps: one that needs attention, else a connected one, else the first.
func integrationState(states []applications.ApplicationConnection) (applications.ApplicationConnection, bool) {
	if len(states) == 0 {
		return applications.ApplicationConnection{}, false
	}
	for _, state := range states {
		switch state.State {
		case applications.ConnectionStateFailed, applications.ConnectionStateCouldntCheck, applications.ConnectionStateNeedsRestart:
			return state, true
		}
	}
	for _, state := range states {
		if state.State == applications.ConnectionStateConnected {
			return state, true
		}
	}
	return states[0], true
}

// followConnection sets the row to the runtime's state. Connected reads
// connected. A failed, unchecked or restart-waiting connection reads Needs
// attention with the Apps page's own line for that state. Connecting, turned
// off, not turned on and a missing app read not connected; the app's own row
// then shows the runtime's words for them.
func followConnection(row *setupIntegration, state applications.ApplicationConnection) {
	row.Installed = state.State != applications.ConnectionStateAppMissing
	switch state.State {
	case applications.ConnectionStateConnected:
		row.Connected = true
	case applications.ConnectionStateConnecting, applications.ConnectionStateTurnedOff, applications.ConnectionStateNotTurnedOn, applications.ConnectionStateAppMissing:
	default:
		row.Attention, _, _ = appWords(state)
	}
}

// setupIntegrationsView is GET /setup/integrations, the Apps page's read.
// It reads the runtime's app states.
func (p *servicePanel) setupIntegrationsView(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	panelJSON(w, struct {
		Integrations []setupIntegration `json:"integrations"`
	}{setupIntegrations(ctx)})
}
