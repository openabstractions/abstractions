package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// maintainIntegrations updates each installed integration whose release
// does not work with this core. It asks nothing.
func (p *servicePanel) maintainIntegrations(ctx context.Context, catalog setup.Catalog) []setup.IntegrationMaintenance {
	core, err := setup.ReleaseVersion()
	if err != nil {
		slog.Warn("maintain integrations: core version: {cause}", "component", "setup", "cause", err)
		return nil
	}
	transfer := setup.PublicTransfer{Machine: panelMachine(), LocalOnly: true}
	results := catalog.MaintainIntegrations(ctx, core, transfer)
	recordIntegrationUpdateTries(ctx, results)
	for _, result := range results {
		switch {
		case result.Updated:
			slog.Info("{integration} {installed} updated to {version} for core {core}", "component", "setup", "integration", result.Title, "installed", installedReleaseWords(result.Installed), "version", result.Target.Version, "core", core)
			p.appActivity.add(applicationActivity{App: result.Title, What: "Updated the OpenAbstractions integration.", Outcome: "Updated"})
		case result.NeedsUpdate:
			slog.Warn("{integration} {installed} needs an update for core {core}: {cause}", "component", "setup", "integration", result.Title, "installed", installedReleaseWords(result.Installed), "core", core, "cause", result.Err)
			p.appActivity.add(applicationActivity{App: result.Title, What: "The OpenAbstractions integration needs an update.", Outcome: "Refused"})
		case errors.Is(result.Err, setup.ErrDesktopIntegrationRunning):
			slog.Info("{integration} {installed} waits until its app is closed", "component", "setup", "integration", result.Title, "installed", installedReleaseWords(result.Installed))
		case result.Err != nil:
			slog.Warn("integration {integration}: {cause}", "component", "setup", "integration", result.Title, "cause", result.Err)
		case result.Target == nil:
			slog.Info("{integration} {installed}: the installed package list holds no newer release", "component", "setup", "integration", result.Title, "installed", installedReleaseWords(result.Installed))
		}
	}
	return results
}

// panelIntegrationCatalog is the catalog Setup maintains integrations from.
func (p *servicePanel) panelIntegrationCatalog(ctx context.Context) (setup.Catalog, error) {
	journal, err := p.setupJournalForPanel()
	if err != nil {
		return setup.Catalog{}, err
	}
	return setupDeclaredCatalog(ctx, journal.Catalog()), nil
}

// integrationUpdatePending reports whether an installed integration no
// longer works with this core and the catalog holds its update. A read
// failure is logged and reads as none.
func (p *servicePanel) integrationUpdatePending(ctx context.Context) bool {
	catalog, err := p.panelIntegrationCatalog(ctx)
	if err != nil {
		slog.Warn("integration update check: {cause}", "component", "panel", "cause", err)
		return false
	}
	core, err := setup.ReleaseVersion()
	if err != nil {
		slog.Warn("integration update check: core version: {cause}", "component", "panel", "cause", err)
		return false
	}
	for _, result := range catalog.PendingIntegrationUpdates(ctx, core) {
		if result.Ready() {
			return true
		}
		if result.Err != nil {
			slog.Warn("integration update check: {integration}: {cause}", "component", "panel", "integration", result.Title, "cause", result.Err)
		}
	}
	return false
}

// outdatedIntegrationLine is the app page's line for app when its installed
// integration needs an update the catalog cannot give yet, "" otherwise.
func outdatedIntegrationLine(results []setup.IntegrationMaintenance, app, title string) string {
	for _, result := range results {
		if string(result.App) == app && result.NeedsUpdate && result.Target == nil {
			return title + " needs a newer OpenAbstractions integration."
		}
	}
	return ""
}

// appIntegrationLine reads Setup's integration check for app. A read failure
// is logged and shows no line.
func (p *servicePanel) appIntegrationLine(ctx context.Context, app, title string) string {
	catalog, err := p.panelIntegrationCatalog(ctx)
	if err != nil {
		slog.Warn("integration check: {cause}", "component", "app page", "cause", err)
		return ""
	}
	core, err := setup.ReleaseVersion()
	if err != nil {
		slog.Warn("integration check: core version: {cause}", "component", "app page", "cause", err)
		return ""
	}
	return outdatedIntegrationLine(catalog.PendingIntegrationUpdates(ctx, core), app, title)
}

// integrationUpdater reads and runs the catalog update of installed
// integrations for the connection page.
type integrationUpdater struct {
	pending func(context.Context) bool
	update  func(context.Context) error
	// wait returns when no app of a pending update runs.
	wait func(context.Context) error
}

// integrationUpdateRoute runs the catalog update of installed integrations
// from the connection page. An update never replaces a running app's
// integration: the reply is "waiting", and a request with wait set holds
// until the app exits, then updates. The request context owns the wait.
func integrationUpdateRoute(key string, integrations integrationUpdater) http.HandlerFunc {
	return guard(key, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", 405)
			return
		}
		var body struct {
			Wait bool `json:"wait"`
		}
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		d.DisallowUnknownFields()
		if d.Decode(&body) != nil || d.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid update request", 400)
			return
		}
		if body.Wait {
			if err := integrations.wait(r.Context()); err != nil {
				http.Error(w, "OpenAbstractions couldn't update the integration. Try again.\n"+err.Error(), http.StatusBadGateway)
				return
			}
		}
		err := integrations.update(r.Context())
		if errors.Is(err, setup.ErrDesktopIntegrationRunning) {
			panelJSON(w, map[string]any{"outcome": "waiting", "integration_update": true})
			return
		}
		if err != nil {
			http.Error(w, "OpenAbstractions couldn't update the integration. Try again.\n"+err.Error(), http.StatusBadGateway)
			return
		}
		panelJSON(w, map[string]any{"outcome": "updated", "integration_update": integrations.pending(r.Context())})
	})
}

// waitIntegrationApps waits until no app of a pending integration update runs.
func (p *servicePanel) waitIntegrationApps(ctx context.Context) error {
	catalog, err := p.panelIntegrationCatalog(ctx)
	if err != nil {
		return err
	}
	core, err := setup.ReleaseVersion()
	if err != nil {
		return err
	}
	return catalog.WaitIntegrationApps(ctx, core)
}

// updateIntegrations runs the catalog update and returns its first failure.
func (p *servicePanel) updateIntegrations(ctx context.Context) error {
	catalog, err := p.panelIntegrationCatalog(ctx)
	if err != nil {
		return err
	}
	for _, result := range p.maintainIntegrations(ctx, catalog) {
		if result.Err != nil {
			return result.Err
		}
	}
	return nil
}

// A helper copy an earlier core placed counts as its integration installed
// only while the agent enrollment on this Panel's machine names it.
func init() {
	setup.AgentEnrollment = setup.AgentEnrollmentOn(func() *client.Machine { return panelMachine() })
}

// installedReleaseWords names an installed release in the log: a helper copy
// an earlier core placed has no release of its own.
func installedReleaseWords(installed string) string {
	if installed == releases.PlacedRelease {
		return "(an earlier copy)"
	}
	return installed
}
