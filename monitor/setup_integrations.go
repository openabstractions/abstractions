package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// An integration is an agent OpenAbstractions connects: each agent of the
// connector roster (nativecli.AgentApplicationBases). Catalog lists every one
// it can offer and Apps lists the ones on this computer and connected, each
// as one row of the same shape: name, caption and a state button. Each
// button runs the flow its integration already has: the declared desktop
// app's integration package step, the agent connection pages, and the
// publisher's download page where OpenAbstractions installs nothing itself.
// An agent with no download page here is installed by its own installer
// and has a row once it is on this computer (ruling 2026-11-28
// adopters-declared-only 1.6).
type setupIntegration struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Caption string `json:"caption"`
	// State names the button: "get" when it is not on this computer,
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

// integrationDownloads are the publishers' download pages. The Panel can
// find the vendor programs and leaves installation to the publisher.
var integrationDownloads = map[setup.AgentParty]string{
	setup.AgentClaude: "https://claude.com/download",
	setup.AgentCodex:  "https://chatgpt.com/download/",
}

var integrationAgentPresent = nativecli.AgentProgramPresent

// integrationEnrolledImage holds the party's enrolled OpenAbstractions
// connector, the connection the agent pages save; the caller closes it. A
// read that fails counts as not connected and writes a log line.
var integrationEnrolledImage = func(ctx context.Context, party setup.AgentParty) (claudePanelImage, bool) {
	image, err := setup.HoldEnrolledAgentImage(ctx, panelMachine(), party)
	if err != nil {
		noteIntegrationReadFailure(ctx, party, err)
		return nil, false
	}
	agentReadBlocked.Delete(string(party))
	return image, true
}

// noteIntegrationReadFailure keeps the setup sentence of a failed enrolled
// connector read for the party's row. A party that was never connected on
// this account reads as not connected with no attention: after an upgrade
// the connector folder holds an earlier agent's image, and the other agents'
// images are simply absent.
func noteIntegrationReadFailure(ctx context.Context, party setup.AgentParty, err error) {
	if ctx.Err() != nil {
		return
	}
	if errors.Is(err, setup.ErrAgentNotConnected) {
		agentReadBlocked.Delete(string(party))
		return
	}
	agentReadBlocked.Store(string(party), agentSetupBlocker(err, product.AgentConnectionTitle(string(party))))
	if !errors.Is(err, os.ErrNotExist) {
		log.Printf("setup: %s connection could not be read: %v", product.AgentConnectionTitle(string(party)), err)
	}
}

// agentReadBlocked keeps, by party, the setup sentence of the last failed
// read of its enrolled connector: an isolated home or a missing helper.
var agentReadBlocked sync.Map

// setupIntegrations lists the roster agents' integrations in title order.
// An app's own integration is the sections its Panel manifest declares.
func setupIntegrations(ctx context.Context, desktop setupDesktopIntegrationFacts) []setupIntegration {
	var rows []setupIntegration
	for _, base := range integrations.Helpers() {
		row := agentIntegration(ctx, setup.AgentParty(integrations.NameOf(base)), desktop)
		if row.Installed || row.Connected || row.Download != "" {
			rows = append(rows, row)
		}
	}
	slices.SortStableFunc(rows, func(a, b setupIntegration) int { return strings.Compare(a.Title, b.Title) })
	return rows
}

// agentIntegration is an agent's row. Its registrations are the names the
// connection writers use: agentConnectionSetup registers the enrolled
// connector under agentImageApplication, and the installed desktop app's
// manifest registers its stock program under the party's name
// (holdInstalledConnectionHost refuses any other).
func agentIntegration(ctx context.Context, party setup.AgentParty, desktop setupDesktopIntegrationFacts) setupIntegration {
	base := integrations.HelperOf(string(party))
	row := setupIntegration{ID: string(party), Title: product.AgentConnectionTitle(string(party)), Caption: "Coding assistant", Page: "/connections/" + string(party),
		Registrations: []string{base}}
	if party == setup.AgentClaude {
		row.Title = "Claude Code"
	}
	if image, ok := integrationEnrolledImage(ctx, party); ok {
		row.Connected = true
		if name := agentImageApplication(image, base); name != base {
			row.Registrations = append(row.Registrations, name)
		}
		//unchecked: the held image was only read; closing it changes nothing
		_ = image.Close()
	}
	if party == installedConnection().party {
		row.Registrations = append(row.Registrations, string(installedConnection().party))
	}
	row.Download = integrationDownloads[party]
	row.Installed = row.Connected || (desktop.App == setup.AppID(party) && desktop.Installed) || integrationAgentPresent(ctx, string(party))
	if !row.Connected {
		row.Attention = agentAttentionFor(string(party))
		if row.Attention == "" {
			if value, ok := agentReadBlocked.Load(string(party)); ok {
				row.Attention, _ = value.(string)
			}
		}
		row.Attention = firstSentence(row.Attention)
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

// setupIntegrationsView is GET /setup/integrations, the Apps page's read.
// It reads the agents' enrollments only.
func (p *servicePanel) setupIntegrationsView(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	var desktop setupDesktopIntegrationFacts
	if journal, err := p.setupJournalForPanel(); err != nil {
		log.Printf("setup: integrations: the desktop app is unreadable: %v", err)
	} else {
		catalog := setupDeclaredCatalog(ctx, journal.Catalog())
		for _, choice := range catalog.Choices {
			if official, declared := catalog.OfficialProgram(choice.ID); declared {
				desktop = setupDesktopIntegrationFacts{App: choice.ID, Installed: desktopProgramPresent(official)}
				break
			}
		}
	}
	panelJSON(w, struct {
		Integrations []setupIntegration `json:"integrations"`
	}{setupIntegrations(ctx, desktop)})
}
