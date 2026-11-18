package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// Leave time to collect stdout inside the owner's minute-long check.
const setupInspectionBudget = 45 * time.Second

// appsRegistrationsInspection is the Apps page's registered-apps read, once,
// with no wait.
const appsRegistrationsInspection = "/apps/registrations?source=applications&wait_ms=0"

// appsRowsInspection is the Apps page's rows: Your apps and Add more, read
// from the installed list of things to add.
const appsRowsInspection = "/apps/rows"

// integrationReleasesInspection is the integrations table the Panel's Setup
// works from: the rows Setup installed for this release, else the build's.
const integrationReleasesInspection = "/setup/integration-releases"

func validSetupInspectionFlags(view string, engine bool, flags []string) bool {
	switch view {
	case "component":
		return engine && len(flags) == 2
	case "integrations":
		return !engine && len(flags) == 1
	default:
		return false
	}
}

func runInstalledSetupInspection(ctx context.Context, out io.Writer, view, engine string) error {
	releaseSettings, err := panelSettingsGuard(ctx)
	if err != nil {
		return err
	}
	defer releaseSettings()
	// Keep the runtime read ceiling of the installed developer observer.
	listen.GuardOutgoingFrames(loopbackFrameGuard)
	return inspectInstalledSetup(ctx, out, new(servicePanel), view, engine)
}

// inspectInstalledSetup serves only fixed GETs from the Panel's Setup owner.
func inspectInstalledSetup(ctx context.Context, out io.Writer, p *servicePanel, view, engine string) error {
	var routes []string
	mux, key := http.NewServeMux(), mint()
	switch {
	case view == "integrations" && engine == "":
		// Apps lists the integration rows and then the registered apps; an
		// app an earlier release registered shows through the second read
		// (ruling 2026-11-28 adopters-declared-only 1.6).
		routes = []string{"/setup/catalog", "/setup/integrations", appsRegistrationsInspection, appsRowsInspection, integrationReleasesInspection, "/activity/elevated"}
		mux.HandleFunc("/activity/elevated", guard(key, p.activityElevated))
		mux.HandleFunc(integrationReleasesInspection, guard(key, p.setupIntegrationReleases))
		mux.HandleFunc("/setup/catalog", guard(key, p.setupCatalog))
		mux.HandleFunc("/setup/integrations", guard(key, p.setupIntegrationsView))
		mux.HandleFunc("/apps/registrations", guard(key, p.appsRegistrations))
		mux.HandleFunc(appsRowsInspection, guard(key, p.appsRows))
	case view == "component" && engine != "":
		if _, err := fixedSetupEngine(setup.AppID(engine)); err != nil {
			return err
		}
		routes = []string{"/setup/feature?engine=" + url.QueryEscape(engine), "/setup/overview"}
		mux.HandleFunc("/setup/feature", guard(key, p.setupFeatureStatus))
		mux.HandleFunc("/setup/overview", guard(key, p.setupInspectionEngines))
	default:
		return errors.New("-inspect-setup requires integrations or component with -inspect-engine")
	}
	window := newPanelResources(panelResourceOriginWindows, mux)
	headers := http.Header{"X-Panel-Key": {key}}
	replies := make(map[string]json.RawMessage, len(routes))
	for _, route := range routes {
		if err := ctx.Err(); err != nil {
			return err
		}
		reply := window.serve(ctx, panelResourceRequest{Method: http.MethodGet, URL: panelResourceOriginWindows + route, Header: headers})
		if route == "/activity/elevated" && (reply.Status != http.StatusOK || !json.Valid(reply.Body)) {
			// Activity is read beside the Setup views; a history that
			// cannot be read now leaves them standing.
			slog.Warn("Setup readback could not read Activity", "component", "setup", "status", reply.Status)
			replies[route] = json.RawMessage(`{"outcome":"unread"}`)
			continue
		}
		if reply.Status != http.StatusOK || !json.Valid(reply.Body) {
			return fmt.Errorf("Setup readback for %s returned status %d", route, reply.Status)
		}
		replies[route] = reply.Body
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(replies)
}

// setupIntegrationReleases answers the integrations table of the Panel's
// Setup catalog, one row per release with its package pin.
func (p *servicePanel) setupIntegrationReleases(w http.ResponseWriter, r *http.Request) {
	journal, err := p.setupJournalForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	type row struct {
		UpgradeCode string `json:"upgrade_code"`
		App         string `json:"app"`
		Version     string `json:"version"`
		File        string `json:"file"`
		SHA256      string `json:"sha256"`
	}
	rows := []row{}
	for _, release := range journal.Catalog().IntegrationReleases {
		rows = append(rows, row{release.UpgradeCode, string(release.App), release.Version, release.File, release.SHA256})
	}
	panelJSON(w, struct {
		Integrations []row `json:"integrations"`
	}{rows})
}

// Component qualification reads the same Engines rows as Overview, without
// selecting defaults, refreshing the model archive, or reading app cards.
func (p *servicePanel) setupInspectionEngines(w http.ResponseWriter, r *http.Request) {
	journal, err := p.setupJournalForPanel()
	if err != nil {
		panelError(w, err)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	catalog := journal.Catalog()
	type engineReadback struct {
		ID      setup.AppID          `json:"id"`
		Kind    string               `json:"kind"`
		Adapter *setup.FeatureStatus `json:"adapter,omitempty"`
	}
	engines := setupEngines(ctx, catalog, journal, setupOffered(catalog))
	rows := make([]engineReadback, 0, len(engines))
	for _, engine := range engines {
		rows = append(rows, engineReadback{ID: engine.ID, Kind: engine.Kind, Adapter: engine.Adapter})
	}
	panelJSON(w, struct {
		Engines []engineReadback `json:"engines"`
	}{rows})
}
