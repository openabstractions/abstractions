package main

import (
	"context"
	"errors"
	"fmt"
	cas "github.com/openabstractions/abstraction-cas/go"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The Apps page's two lists: Your apps, each with the state the runtime
// computes for it, and Add more, the list of things to add.
// The Panel draws both and holds no app name.

// appStates reads this account's apps and their states from the runtime's
// applications operator.
var appStates = func(ctx context.Context) ([]applications.ApplicationConnection, error) {
	observe, err := appStatesObserver(ctx)
	if err != nil {
		return nil, err
	}
	return readAppStatePages(observe)
}

type observeAppStates = func(cursor string, waitMs int64) (applications.ApplicationConnectionPage, error)

var appStatesObserver = func(ctx context.Context) (observeAppStates, error) {
	binding, err := panelMachine().ResolveService(ctx, "abstraction.facade/applications@3", facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return applications.NewApplicationsOperatorClient(panelApplicationsTransport(binding.Transport()).WithContext(ctx)).ObserveConnections, nil
}

// appStatesWaitMs is the longest single wait ObserveConnections takes.
const appStatesWaitMs = 30000

// appConnectionSettled returns the app states of the first snapshot in which
// the runtime no longer connects the app named name, or any app when name is
// empty. A page that is gone ends the wait through ctx.
func appConnectionSettled(ctx context.Context, name string) ([]applications.ApplicationConnection, error) {
	return appStatesWhen(ctx, func(rows []applications.ApplicationConnection) bool {
		return !slices.ContainsFunc(rows, func(r applications.ApplicationConnection) bool {
			return r.State == applications.ConnectionStateConnecting && (name == "" || r.Application == name)
		})
	})
}

// appConnectionShown returns the app states of the first snapshot that holds
// a row for the app named name. The runtime reports each change of its
// snapshot; the wait ends with the page through ctx.
func appConnectionShown(ctx context.Context, name string) ([]applications.ApplicationConnection, error) {
	return appStatesWhen(ctx, func(rows []applications.ApplicationConnection) bool {
		return slices.ContainsFunc(rows, func(r applications.ApplicationConnection) bool { return r.Application == name })
	})
}

// appStatesWhen returns the first snapshot for which done is true, waiting on
// the runtime's report of each new snapshot.
func appStatesWhen(ctx context.Context, done func([]applications.ApplicationConnection) bool) ([]applications.ApplicationConnection, error) {
	observe, err := appStatesObserver(ctx)
	if err != nil {
		return nil, err
	}
	cursor, waitMs := "", int64(0)
	for {
		rows, snapshot, err := readAppStateSnapshot(observe, cursor, waitMs)
		if err != nil {
			return nil, err
		}
		if done(rows) {
			return rows, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cursor, waitMs = snapshot, appStatesWaitMs
	}
}

// readAppStatePages reads every page of one snapshot: it follows next until
// it is empty, and starts again from a reply whose cursor names another
// snapshot, which is that snapshot's first page. Only a whole snapshot is
// returned.
func readAppStatePages(observe observeAppStates) ([]applications.ApplicationConnection, error) {
	rows, _, err := readAppStateSnapshot(observe, "", 0)
	return rows, err
}

// readAppStateSnapshot is readAppStatePages that first waits at most waitMs
// while the snapshot named cursor is current; it also returns the cursor of
// the snapshot it read.
func readAppStateSnapshot(observe observeAppStates, cursor string, waitMs int64) ([]applications.ApplicationConnection, string, error) {
	var rows []applications.ApplicationConnection
	snapshot := ""
	for {
		page, err := observe(cursor, waitMs)
		waitMs = 0
		if err != nil {
			return nil, "", err
		}
		if page.Outcome != applications.OutcomePage {
			return nil, "", fmt.Errorf("the app states answered %v: %s", page.Outcome, page.Reason)
		}
		if page.Cursor != snapshot {
			snapshot, rows = page.Cursor, []applications.ApplicationConnection{}
		}
		rows = append(rows, page.Applications...)
		if page.Next == "" {
			return rows, snapshot, nil
		}
		cursor = page.Next
	}
}

// appsRow is one drawn row: its title, its line and at most one button.
// Act names what the button does: "turn_on", "retry" or "get" (a web page
// in Href). Since is the app page's line on what made the connection.
type appsRow struct {
	Application string `json:"application"`
	Title       string `json:"title"`
	Line        string `json:"line"`
	Note        string `json:"note,omitempty"`
	Tone        string `json:"tone,omitempty"`
	Button      string `json:"button,omitempty"`
	Act         string `json:"act,omitempty"`
	Href        string `json:"href,omitempty"`
	Page        bool   `json:"page,omitempty"`
	Since       string `json:"since,omitempty"`
	// Group is the Catalog group of a row that can be added: agent, app or
	// engine.
	Group string `json:"group,omitempty"`
	// The app page's About group: the integration's version and install
	// day, and the app's own version. Each is empty when unknown.
	IntegrationVersion string `json:"integration_version,omitempty"`
	Installed          string `json:"installed,omitempty"`
	AppVersion         string `json:"app_version,omitempty"`
	// Asking is the sentence the app page shows while an enrollment this
	// Panel started for the app waits for the person's answer.
	Asking string `json:"asking,omitempty"`
	// Running is whether the runtime reads the app's programs as running.
	Running bool `json:"running,omitempty"`
}

// appWords is a row's one sentence, its sign and its button for each state
// the runtime reports. A state this Panel does not know logs a line and
// reads as something that went wrong, with Try again.
func appWords(r applications.ApplicationConnection) (line, tone, act string) {
	publisher := ""
	if r.Publisher == "" {
		publisher = " · Unknown publisher"
	}
	switch r.State {
	case applications.ConnectionStateConnected:
		switch {
		case r.Running && r.Chats == 1:
			return "Connected · Running in 1 chat", "ok", ""
		case r.Running && r.Chats > 1:
			return fmt.Sprintf("Connected · Running in %d chats", r.Chats), "ok", ""
		case r.Running:
			return "Connected · Running", "ok", ""
		}
		return "Connected · Not running", "ok", ""
	case applications.ConnectionStateNeedsRestart:
		return "Restart " + integratedApp(r.Title) + " to finish connecting.", "warn", ""
	case applications.ConnectionStateConnecting:
		return "Connecting", "", ""
	case applications.ConnectionStateCouldntCheck:
		return strings.TrimSpace("Couldn't check " + r.Title + " just now. " + r.Reason), "warn", "retry"
	case applications.ConnectionStateFailed:
		if reason := strings.TrimSpace(r.Reason); reason != "" {
			return reason, "bad", "retry"
		}
	case applications.ConnectionStateTurnedOff:
		return "Turned off" + publisher, "", "turn_on"
	case applications.ConnectionStateNotTurnedOn:
		return "Not turned on yet" + publisher, "", "turn_on"
	case applications.ConnectionStateAppMissing:
		return integratedApp(r.Title) + " isn't installed", "", "get"
	case applications.ConnectionStateWaitingForYou:
		return r.Title + " was changed · Waiting for your answer", "warn", "turn_on"
	default:
		slog.Info("{app} has no known state {state}", "component", "apps", "app", r.Application, "state", r.State)
	}
	return "Something went wrong with " + r.Title, "bad", "retry"
}

// appSince says what made a connected app's connection, and when.
// appDay is an RFC 3339 time as the day a person reads, or empty.
func appDay(stamp string) string {
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		return ""
	}
	return at.Local().Format("2 January 2006")
}

// appSince is the connected row's date: "Connected when you installed it
// on <date>" when this account's install connected it, else "Connected on
// <date>". A row that needs a restart shows only its restart sentence; the
// date returns once it is connected.
func appSince(r applications.ApplicationConnection) string {
	if r.State != applications.ConnectionStateConnected {
		return ""
	}
	day := func(stamp string) string {
		at, err := time.Parse(time.RFC3339, stamp)
		if err != nil {
			return ""
		}
		return at.Local().Format("2 January")
	}
	if r.ConnectedBy != nil {
		switch *r.ConnectedBy {
		case applications.ConnectedByYourInstall:
			if d := day(r.InstalledAt); d != "" {
				return "Connected when you installed it on " + d
			}
		}
	}
	if d := day(r.ConnectedAt); d != "" {
		return "Connected on " + d
	}
	return ""
}

// yourAppRow draws one of the runtime's rows. Get <App> opens the app's own
// download page from the list of things to add; with none listed the row
// has no button.
func yourAppRow(r applications.ApplicationConnection, appDownload string) appsRow {
	line, tone, act := appWords(r)
	row := appsRow{Application: r.Application, Title: r.Title, Line: line, Tone: tone, Page: true, Since: appSince(r),
		IntegrationVersion: r.IntegrationVersion, Installed: appDay(r.InstalledAt), AppVersion: r.AppVersion, Running: r.Running}
	if appConnectAsking(r.Application) {
		row.Asking = appConnectAskingLine
	}
	switch act {
	case "turn_on":
		row.Button, row.Act = "Turn on", act
	case "retry":
		row.Button, row.Act = "Try again", act
	case "get":
		if download := webPage(appDownload); download != "" {
			row.Button, row.Act, row.Href = "Get "+integratedApp(r.Title), "get", download
		}
	}
	return row
}

// appCatalog is the list of things to add, the "catalog" member of the
// releases table.
type appCatalog struct {
	Serial  int64             `json:"serial"`
	Entries []appCatalogEntry `json:"entries"`
}

type appCatalogEntry struct {
	Application  string `json:"application"`
	Title        string `json:"title"`
	Kind         string `json:"kind"`
	Download     string `json:"download"`
	InstallerURL string `json:"installer_url"`
	Size         int64  `json:"size"`
	SHA256       string `json:"sha256"`
	Signer       string `json:"signer"`
	MinimumCore  string `json:"minimum_core"`
	AppDownload  string `json:"app_download"`
	Needs        string `json:"needs"`
	// AgentHost is how the integration's agent is found on a computer, a
	// copy of its Panel manifest's agent_host; nil when the list has none.
	AgentHost *appAgentHost `json:"agent_host,omitempty"`
	// AppMissing is set by the list's reader when the entry's own app is
	// not on this PC.
	AppMissing bool `json:"-"`
}

// appAgentHost are the finding fields of an agent_host.
type appAgentHost struct {
	Program       string   `json:"program,omitempty"`
	UninstallKey  string   `json:"uninstall_key,omitempty"`
	PackageFamily string   `json:"package_family,omitempty"`
	BundleID      string   `json:"bundle_id,omitempty"`
	Programs      []string `json:"programs,omitempty"`
}

// declaration is h as the registration's AgentHost.
func (h *appAgentHost) declaration() *registration.AgentHost {
	return &registration.AgentHost{Program: h.Program, UninstallKey: h.UninstallKey, PackageFamily: h.PackageFamily,
		BundleID: h.BundleID, Programs: h.Programs}
}

// appCatalogPath is where Setup installs the releases table that carries
// the list: the catalog folder of the install root, the parent of the
// Panel's tools folder.
var appCatalogPath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return appCatalogFor(exe), nil
}

// appCatalogFor is the releases table's path for a Panel program at exe.
func appCatalogFor(exe string) string {
	return filepath.Join(releases.CatalogFolder(exe), releases.InstalledTableName)
}

// readAppCatalog reads the list and its time: the list in the last checked
// copy of the package feed, else the one the installation's releases table
// carries. A missing or damaged list is an error the page reports in one
// line.
func readAppCatalog() (appCatalog, time.Time, error) {
	installed, at, err := installedAppCatalog()
	// The kept feed counts while its list is at least as new as the
	// installation's; an update brings a newer list without the network.
	if list, checked, ok := feedAppCatalog(); ok && (err != nil || list.Serial >= installed.Serial) {
		return list, checked, nil
	}
	return installed, at, err
}

// installedAppCatalog is the list the installation's releases table carries.
func installedAppCatalog() (appCatalog, time.Time, error) {
	table, err := appCatalogPath()
	if err != nil {
		return appCatalog{}, time.Time{}, err
	}
	doc, err := cas.ReadLimit(table, releases.FeedLimit)
	if err != nil {
		return appCatalog{}, time.Time{}, err
	}
	list, ok := releasesCatalog(doc)
	if !ok {
		return appCatalog{}, time.Time{}, errors.New("the list is damaged")
	}
	info, err := os.Stat(table)
	if err != nil {
		return appCatalog{}, time.Time{}, err
	}
	return list, info.ModTime(), nil
}

// webPage is an https address, "" otherwise.
func webPage(address string) string {
	if strings.HasPrefix(address, "https://") && !strings.ContainsAny(address, " \t\r\n") {
		return address
	}
	return ""
}

// notReleasedYet is the line of a list entry with nothing to install yet;
// Add more leaves such an entry out.
const notReleasedYet = "Not released yet"

// appIntegrationUpdates is Setup's check of the installed integrations
// against this OpenAbstractions; tests replace it. A read failure is logged
// and reads as none.
var appIntegrationUpdates = func(p *servicePanel, ctx context.Context) []setup.IntegrationMaintenance {
	catalog, err := p.panelIntegrationCatalog(ctx)
	if err != nil {
		slog.Warn("integration check: {cause}", "component", "apps", "cause", err)
		return nil
	}
	core, err := setup.ReleaseVersion()
	if err != nil {
		slog.Warn("integration check: core version: {cause}", "component", "apps", "cause", err)
		return nil
	}
	return catalog.PendingIntegrationUpdates(ctx, core)
}

// withIntegrationUpdate words a row whose integration waits for an update.
// Integration updates run by themselves; while the app runs, the update
// waits for the app to close. An update the catalog holds is available,
// with Update; it reads as failed only after a try of that release failed,
// with the reason and Try again. An installed release with no newer one on
// this PC keeps the row's own line: its helper works on with this core.
func withIntegrationUpdate(row appsRow, s applications.ApplicationConnection, updates []setup.IntegrationMaintenance,
	tries map[string]integrationUpdateTry) appsRow {
	app := integratedApp(s.Title)
	for _, u := range updates {
		if !u.NeedsUpdate && !u.Rebuild || string(u.App) != s.Application && string(u.App) != listedApplication(s.Application) {
			continue
		}
		reason, failed := failedTry(tries, u.Target)
		switch {
		case u.Ready() && s.Running:
			row.Note = "Updates when you close " + app + "."
		case u.Ready() && failed:
			row.Line, row.Tone, row.Button, row.Act, row.Href = "Couldn't update OpenAbstractions for "+app+".", "bad", "Try again", "update", ""
			row.Note = updateFailureNote(reason)
		case u.Ready():
			row.Button, row.Act, row.Href = "Update", "update", ""
			row.Note = "An update of OpenAbstractions for " + app + " is available."
		default:
			row.Note = "OpenAbstractions for " + app + " has no newer release on this PC yet."
		}
		if u.Err != nil {
			slog.Warn("integration update of {app}: {cause}", "component", "apps", "app", s.Title, "cause", u.Err)
		}
		return row
	}
	return row
}

// updateFailureNote is the row's details of a failed update: the reason
// the pass recorded, or a plain sentence when it recorded none.
func updateFailureNote(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return "The update did not finish."
	}
	if len(reason) > 300 {
		reason = reason[:300] + "…"
	}
	return "The update did not finish: " + reason
}

// addMoreRow words one list entry. An entry with nothing to install for
// this core, or one that names what it needs, has no button.
func addMoreRow(e appCatalogEntry) appsRow {
	row := appsRow{Application: e.Application, Title: e.Title, Group: catalogGroup(e)}
	adds := "Adds OpenAbstractions to " + e.Title
	if e.Size > 0 {
		adds += " · " + appsBytes(e.Size)
	}
	switch {
	case strings.TrimSpace(e.Needs) != "":
		row.Line = strings.TrimSpace(e.Needs)
	case webPage(e.Download) == "" || e.InstallerURL == "":
		row.Line = notReleasedYet
	case e.AppMissing:
		row.Line, row.Note = adds, e.Title+" isn't installed"
		if download := webPage(e.AppDownload); download != "" {
			row.Button, row.Act, row.Href = "Get "+e.Title, "get", download
		}
	default:
		row.Line, row.Button, row.Act, row.Href = adds, "Get", "get", webPage(e.Download)
	}
	return row
}

// catalogGroup is the Catalog group of an entry: an engine package, an
// agent integration (its entry says how its agent is found), or an app
// integration.
func catalogGroup(e appCatalogEntry) string {
	if _, ok := product.EngineInstallerOf(e.Application); ok {
		return "engine"
	}
	if e.AgentHost != nil {
		return "agent"
	}
	return "app"
}

// appsBytes is a size in whole megabytes, or gigabytes from 1000 MB.
func appsBytes(n int64) string {
	return setup.AppsBytes(n)
}

// appsRowsPage is GET /apps/rows.
type appsRowsPage struct {
	Yours   []appsRow `json:"yours"`
	More    []appsRow `json:"more"`
	Listed  int64     `json:"listed,omitempty"`
	Unread  bool      `json:"unread,omitempty"`
	Offline bool      `json:"offline,omitempty"`
}

// engineInstalled reports whether the engine listed as id is on this
// computer: its package places the engine's program in its own root,
// tools\engines\<id>, or a core that carried it left it in the tools folder.
func engineInstalled(id string) bool {
	engine, ok := product.EngineInstallerOf(id)
	if !ok {
		return false
	}
	list, err := appCatalogPath()
	if err != nil {
		return false
	}
	tools := filepath.Join(filepath.Dir(filepath.Dir(list)), "tools")
	for _, program := range []string{filepath.Join(tools, "engines", id, engine.Program), filepath.Join(tools, engine.Program)} {
		if info, err := os.Lstat(program); err == nil && info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// listedApplication is the id under which the list of things to add names a
// registered app. An integration of the catalogue registers under its helper's
// name and is listed under its app's; every other app has one name.
func listedApplication(registered string) string {
	if name := integrations.NameOf(registered); name != "" {
		return name
	}
	return registered
}

// appsRows answers the Apps list's rows. With ?answered=<application> the
// reply waits until the question that application's Turn on put to the person
// is over. With ?settled=<application> it waits until the runtime no longer
// connects that application, and with an empty ?settled= any application;
// the rows are those of that moment, so none of them says Connecting. With
// ?shows=<application> it waits until the runtime's states hold that
// application.
func (p *servicePanel) appsRows(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	if name := r.URL.Query().Get("answered"); name != "" {
		appConnectAnswered(ctx, name)
	}
	readStates := appStates
	q := r.URL.Query()
	wait, waitFor := appConnectionSettled, q.Get("settled")
	if q.Has("shows") {
		wait, waitFor = appConnectionShown, q.Get("shows")
	}
	if q.Has("settled") || q.Has("shows") {
		settled, err := wait(ctx, waitFor)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("waiting for the app states: {cause}", "component", "apps", "cause", err)
			}
			panelError(w, err)
			return
		}
		readStates = func(context.Context) ([]applications.ApplicationConnection, error) { return settled, nil }
	}
	page := appsRowsPage{Yours: []appsRow{}, More: []appsRow{}}
	startAppFeedRead()
	list, at, listErr := readAppCatalog()
	appDownloads := map[string]string{}
	for _, e := range list.Entries {
		appDownloads[e.Application] = e.AppDownload
	}
	installed := map[string]bool{}
	states, err := readStates(ctx)
	switch {
	case err != nil:
		slog.Warn("the app states are unreadable: {cause}", "component", "apps", "cause", err)
	default:
		updates, tries := appIntegrationUpdates(p, ctx), integrationUpdateTries(p, ctx)
		for _, s := range states {
			if s.Application == "" || s.Title == "" {
				slog.Warn("a state record without a name or title is left out", "component", "apps")
				continue
			}
			listed := listedApplication(s.Application)
			if installed[listed] || installed[s.Application] {
				slog.Warn("{app} is listed once; its second record {app2} is left out", "component", "apps", "app", s.Title, "app2", s.Application)
				continue
			}
			installed[listed], installed[s.Application] = true, true
			page.Yours = append(page.Yours, withIntegrationUpdate(yourAppRow(s, appDownloads[listed]), s, updates, tries))
		}
		removedPublisherNotes(states, page.Yours)
	}
	if err := listErr; err != nil {
		slog.Warn("the list of things to add is unreadable: {cause}", "component", "apps", "cause", err)
		page.Unread = true
	} else {
		page.Listed = at.UnixMilli()
		if checked, offline := appFeedOffline(); offline {
			page.Offline, page.Listed = true, checked.UnixMilli()
		}
		ready, waiting := []appsRow{}, []appsRow{}
		for _, e := range list.Entries {
			if e.Application == "" || e.Title == "" || installed[e.Application] || engineInstalled(e.Application) {
				continue
			}
			row := addMoreRow(e)
			if row.Line == notReleasedYet {
				continue
			}
			if row.Button == "" {
				waiting = append(waiting, row)
			} else {
				ready = append(ready, row)
			}
		}
		byTitle := func(rows []appsRow) {
			sort.SliceStable(rows, func(i, j int) bool { return strings.ToLower(rows[i].Title) < strings.ToLower(rows[j].Title) })
		}
		byTitle(ready)
		byTitle(waiting)
		page.More = append(ready, waiting...)
	}
	panelJSON(w, page)
}

// removedPublisherNotes marks each app not yet turned on whose publisher also
// signed an app the person removed: "From <publisher>, whose <title> you
// removed." The removed app's row is the runtime's turned-off row with its
// publisher subject; a row without a publisher subject is never marked.
func removedPublisherNotes(states []applications.ApplicationConnection, rows []appsRow) {
	removed := map[string]applications.ApplicationConnection{}
	for _, s := range states {
		if signer, _, ok := publisherSigner(s.Publisher); ok && s.State == applications.ConnectionStateTurnedOff {
			removed[signer] = s
		}
	}
	if len(removed) == 0 {
		return
	}
	for _, s := range states {
		if s.State != applications.ConnectionStateNotTurnedOn {
			continue
		}
		signer, name, ok := publisherSigner(s.Publisher)
		r, found := removed[signer]
		if !ok || !found || r.Application == s.Application {
			continue
		}
		for i := range rows {
			if rows[i].Application == s.Application && rows[i].Note == "" {
				rows[i].Note = "From " + name + ", whose " + r.Title + " you removed."
			}
		}
	}
}

// publisherSigner is the signer part of a publisher subject and the
// publisher's name a person reads.
func publisherSigner(subject string) (signer, name string, ok bool) {
	p, ok := identity.ParsePublisherSubject(subject)
	if !ok {
		return "", "", false
	}
	signer, _, _ = strings.Cut(subject, "/")
	name = p.Organization
	if name == "" {
		name = p.CommonName
	}
	if name == "" {
		name = p.Team
	}
	return signer, name, name != ""
}
