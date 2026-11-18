package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Setup's desktop integration is driven by the app's declaration: the
// official program an app runs from is the agent_host its kept Panel
// manifest declares beside an agent section (ruling 2026-11-28
// adopters-declared-only 1.6 and 2.3). Setup names no app and holds no
// vendor pin. An app that declares no host, or whose declaration is
// unreadable, gets no desktop integration; the unreadable one writes one
// log line.

// setupDeclaredHosts reads the official program each declaring app of
// catalog (Catalog.DeclaringApps) declares, through the runtime's person door (operator@1
// ReadPanel). Tests replace it.
var setupDeclaredHosts = readSetupDeclaredHosts

func readSetupDeclaredHosts(ctx context.Context, catalog setup.Catalog) map[setup.AppID]setup.OfficialProgram {
	hosts := map[setup.AppID]setup.OfficialProgram{}
	var door appPanelOperator
	for _, app := range catalog.DeclaringApps() {
		if door == nil {
			opened, err := appPanelDoor(ctx)
			if err != nil {
				slog.Warn("the apps' declared programs are unreadable: {cause}", "component", "setup", "cause", err)
				return hosts
			}
			door = opened
		}
		reading, err := readDeclaredPanel(door, app)
		switch {
		case err != nil:
			slog.Warn("the declared program of {id} is unreadable: {cause}", "component", "setup", "id", app, "cause", err)
			continue
		case reading.Outcome == applications.OutcomeUnknown:
			continue
		case reading.Outcome != applications.OutcomePage:
			slog.Warn("the declared program of {id} is unreadable: {outcome} {reason}", "component", "setup", "id", app, "outcome", reading.Outcome, "reason", reading.Reason)
			continue
		}
		if host, ok := declaredOfficialProgram(reading); ok {
			hosts[app] = host
		}
	}
	return hosts
}

// declaredHostOf is the official program app's kept Panel manifest declares
// (declaredOfficialProgram), read through the runtime's person door. The
// runtime keeps the declaration only for an image OA's release signer signed
// that declares an agent section (readPanel). An app that declares none has
// none; an unreadable declaration writes one log line and has none. Tests
// replace it.
var declaredHostOf = func(ctx context.Context, app setup.AppID) (setup.OfficialProgram, bool) {
	door, err := appPanelDoor(ctx)
	if err != nil {
		declaredHostUnreadable(app, err.Error())
		return setup.OfficialProgram{}, false
	}
	reading, err := readDeclaredPanel(door, app)
	switch {
	case err != nil:
		declaredHostUnreadable(app, err.Error())
		return setup.OfficialProgram{}, false
	case reading.Outcome == applications.OutcomeUnknown:
		declaredHostUnreadable(app, "")
		return setup.OfficialProgram{}, false
	case reading.Outcome != applications.OutcomePage:
		declaredHostUnreadable(app, reading.Outcome.String()+" "+reading.Reason)
		return setup.OfficialProgram{}, false
	}
	declaredHostUnreadable(app, "")
	return declaredOfficialProgram(reading)
}

// readDeclaredPanel reads app's kept Panel manifest. An app connected through
// an integration package has its declaration kept under the integration's
// helper name (integrations.HelperOf), which is read when the app's own name
// is unknown.
func readDeclaredPanel(door appPanelOperator, app setup.AppID) (applications.PanelReading, error) {
	reading, err := door.ReadPanel(string(app))
	if err != nil || reading.Outcome != applications.OutcomeUnknown {
		return reading, err
	}
	helper := integrations.HelperOf(string(app))
	if helper == "" || helper == string(app) {
		return reading, nil
	}
	return door.ReadPanel(helper)
}

// declaredHostCauses is the last cause logged for each app whose declared
// program was unreadable.
var declaredHostCauses sync.Map

// declaredHostUnreadable writes one log line when app's declared program
// becomes unreadable for a new cause; the same cause on a later read writes
// nothing. An empty cause is a read that answered, which forgets the last.
func declaredHostUnreadable(app setup.AppID, cause string) {
	if cause == "" {
		declaredHostCauses.Delete(app)
		return
	}
	if last, ok := declaredHostCauses.Swap(app, cause); ok && last == cause {
		return
	}
	slog.Warn("the declared program of {app} is unreadable: {cause}", "component", "applications", "app", app, "cause", cause)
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
		slog.Warn("{manifest} declares an official program Setup cannot use", "component", "setup", "manifest", manifest.Name)
		return setup.OfficialProgram{}, false
	}
	return setup.OfficialProgram{LocalAppData: host.Program, Signer: host.Signer, UninstallKey: host.UninstallKey}, true
}

// setupDeclaredCatalog is catalog with the official programs its apps
// declare now.
func setupDeclaredCatalog(ctx context.Context, catalog setup.Catalog) setup.Catalog {
	return catalog.WithDeclaredHosts(setupDeclaredHosts(ctx, catalog))
}
