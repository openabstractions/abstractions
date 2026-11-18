package main

import (
	"context"
	"log"
	"path/filepath"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Setup's desktop integration is driven by the app's declaration: the
// official program an app runs from is the agent_host its kept Panel
// manifest declares beside an agent section (ruling 2026-11-28
// adopters-declared-only 1.6 and 2.3). Setup names no app and holds no
// vendor pin. An app that declares no host, or whose declaration is
// unreadable, gets no desktop integration; the unreadable one writes one
// log line.

// setupDeclaredHosts reads the official program each application choice of
// catalog declares, through the runtime's person door (operator@1
// ReadPanel). Tests replace it.
var setupDeclaredHosts = readSetupDeclaredHosts

func readSetupDeclaredHosts(ctx context.Context, catalog setup.Catalog) map[setup.AppID]setup.OfficialProgram {
	hosts := map[setup.AppID]setup.OfficialProgram{}
	var door appPanelOperator
	for _, choice := range catalog.Choices {
		if !choice.Application {
			continue
		}
		if door == nil {
			opened, err := appPanelDoor(ctx)
			if err != nil {
				log.Printf("setup: the apps' declared programs are unreadable: %v", err)
				return hosts
			}
			door = opened
		}
		reading, err := door.ReadPanel(string(choice.ID))
		switch {
		case err != nil:
			log.Printf("setup: the declared program of %s is unreadable: %v", choice.ID, err)
			continue
		case reading.Outcome == applications.OutcomeUnknown:
			continue
		case reading.Outcome != applications.OutcomePage:
			log.Printf("setup: the declared program of %s is unreadable: %s %s", choice.ID, reading.Outcome, reading.Reason)
			continue
		}
		if host, ok := declaredOfficialProgram(reading); ok {
			hosts[choice.ID] = host
		}
	}
	return hosts
}

// declaredOfficialProgram is the official program a kept Panel manifest
// declares: its agent_host, honoured only beside an agent section, with a
// clean relative program path and a P-06 publisher key.
func declaredOfficialProgram(reading applications.PanelReading) (setup.OfficialProgram, bool) {
	manifest := reading.Manifest
	if manifest == nil || manifest.AgentHost == nil || !panelDeclaresAgent(manifest) {
		return setup.OfficialProgram{}, false
	}
	if manifest.AgentHost.PackageFamily != "" || manifest.AgentHost.BundleID != "" {
		// The package manager installs a packaged host; Setup installs only hosts named by path.
		return setup.OfficialProgram{}, false
	}
	host := manifest.AgentHost
	program := filepath.FromSlash(host.Program)
	if !filepath.IsLocal(program) || filepath.Clean(program) != program || !strings.HasPrefix(host.Signer, "authenticode-dn-sha256:") {
		log.Printf("setup: %s declares an official program Setup cannot use", manifest.Name)
		return setup.OfficialProgram{}, false
	}
	return setup.OfficialProgram{LocalAppData: host.Program, Signer: host.Signer, UninstallKey: host.UninstallKey}, true
}

// setupDeclaredCatalog is catalog with the official programs its apps
// declare now.
func setupDeclaredCatalog(ctx context.Context, catalog setup.Catalog) setup.Catalog {
	return catalog.WithDeclaredHosts(setupDeclaredHosts(ctx, catalog))
}

// setupDesktopApp is the desktop integration Setup shows: the app this
// release's integration package names, else an app that declares its
// official program. It is empty when neither exists.
func setupDesktopApp(catalog setup.Catalog) setupDesktopIntegrationFacts {
	if catalog.DesktopIntegration != nil {
		return readDesktopIntegration(catalog, catalog.DesktopIntegration.App)
	}
	for _, choice := range catalog.Choices {
		if choice.Application && choice.Official != nil {
			return readDesktopIntegration(catalog, choice.ID)
		}
	}
	return setupDesktopIntegrationFacts{}
}
