package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// The Apps page's two lists: Your apps, each with the state the runtime
// computes for it, and Add more, the list of things to add (apps.json).
// The Panel draws both and holds no app name.

// errAppStatesNotServed says the runtime serves no app states yet.
var errAppStatesNotServed = errors.New("the runtime serves no app states")

// appStates reads this account's apps and their states from the runtime's
// applications operator. A runtime from before ObserveConnections answers
// unknown_method, and the page then keeps its older rows.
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
		if !slices.ContainsFunc(rows, func(r applications.ApplicationConnection) bool {
			return r.State == applications.ConnectionStateConnecting && (name == "" || r.Application == name)
		}) {
			return rows, nil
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
			var service *applications.ServiceError
			if errors.As(err, &service) && service.Code == applications.ServiceErrorCodeUnknownMethod {
				return nil, "", errAppStatesNotServed
			}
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
	default:
		log.Printf("apps: %s has no known state %q", r.Application, r.State)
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

// appCatalog is the list of things to add, apps.json.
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
	// AppMissing is set by the list's reader when the entry's own app is
	// not on this computer.
	AppMissing bool `json:"-"`
}

// appCatalogPath is where Setup installs the list: the catalog folder of
// the install root, the parent of the Panel's tools folder.
var appCatalogPath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return appCatalogFor(exe), nil
}

// appCatalogFor is the list's path for a Panel program at exe.
func appCatalogFor(exe string) string {
	return filepath.Join(releases.CatalogFolder(exe), "apps.json")
}

// readAppCatalog reads the list and its time. A missing or damaged list is
// an error the page reports in one line.
func readAppCatalog() (appCatalog, time.Time, error) {
	path, err := appCatalogPath()
	if err != nil {
		return appCatalog{}, time.Time{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		return appCatalog{}, time.Time{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return appCatalog{}, time.Time{}, err
	}
	var list appCatalog
	decoder := json.NewDecoder(io.LimitReader(f, 1<<20))
	if err := decoder.Decode(&list); err != nil {
		return appCatalog{}, time.Time{}, fmt.Errorf("the list is damaged: %w", err)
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
		log.Printf("apps: integration check: %v", err)
		return nil
	}
	core, err := setup.ReleaseVersion()
	if err != nil {
		log.Printf("apps: integration check: core version: %v", err)
		return nil
	}
	return catalog.PendingIntegrationUpdates(ctx, core)
}

// withIntegrationUpdate words a row whose integration waits for an update.
// Integration updates run by themselves; while the app runs, the update
// waits for the app to close. An update that could not run says so, with
// Try again when the catalog holds the release.
func withIntegrationUpdate(row appsRow, s applications.ApplicationConnection, updates []setup.IntegrationMaintenance) appsRow {
	app := integratedApp(s.Title)
	for _, u := range updates {
		if !u.NeedsUpdate || string(u.App) != s.Application && string(u.App) != listedApplication(s.Application) {
			continue
		}
		switch {
		case u.Ready() && s.Running:
			row.Note = "Updates when you close " + app + "."
		case u.Ready():
			row.Line, row.Tone, row.Button, row.Act, row.Href = "Couldn't update OpenAbstractions for "+app+".", "bad", "Try again", "update", ""
			row.Note = "The update did not finish."
			if u.Err != nil {
				log.Printf("apps: integration update of %s: %v", s.Title, u.Err)
			}
		default:
			row.Line, row.Tone, row.Button, row.Act, row.Href = "Couldn't update OpenAbstractions for "+app+".", "bad", "", "", ""
			row.Note = "No release of it works with this OpenAbstractions yet."
		}
		return row
	}
	return row
}

// addMoreRow words one list entry. An entry with nothing to install for
// this core, or one that names what it needs, has no button.
func addMoreRow(e appCatalogEntry) appsRow {
	row := appsRow{Application: e.Application, Title: e.Title}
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

// appsBytes is a size in whole megabytes, or gigabytes from 1000 MB.
func appsBytes(n int64) string {
	mb := (n + 1<<19) >> 20
	if mb < 1 {
		mb = 1
	}
	if mb < 1000 {
		return fmt.Sprintf("%d MB", mb)
	}
	return strings.TrimSuffix(fmt.Sprintf("%.1f", float64(n)/(1<<30)), ".0") + " GB"
}

// appsRowsPage is GET /apps/rows.
type appsRowsPage struct {
	// Served is false while the runtime serves no app states; the page
	// then keeps its older Your apps rows.
	Served  bool      `json:"served"`
	Yours   []appsRow `json:"yours"`
	More    []appsRow `json:"more"`
	Listed  int64     `json:"listed,omitempty"`
	Unread  bool      `json:"unread,omitempty"`
	Offline bool      `json:"offline,omitempty"`
}

// engineInstalled reports whether the engine listed as id is on this
// computer: its installer places the engine's program in the Panel's own
// tools folder.
func engineInstalled(id string) bool {
	engine, ok := product.EngineInstallerOf(id)
	if !ok {
		return false
	}
	list, err := appCatalogPath()
	if err != nil {
		return false
	}
	info, err := os.Lstat(filepath.Join(filepath.Dir(filepath.Dir(list)), "tools", engine.Program))
	return err == nil && info.Mode().IsRegular()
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
// the rows are those of that moment, so none of them says Connecting.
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
	if q := r.URL.Query(); q.Has("settled") {
		settled, err := appConnectionSettled(ctx, q.Get("settled"))
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("apps: waiting for a connection to finish: %v", err)
			}
			panelError(w, err)
			return
		}
		readStates = func(context.Context) ([]applications.ApplicationConnection, error) { return settled, nil }
	}
	page := appsRowsPage{Yours: []appsRow{}, More: []appsRow{}}
	list, at, listErr := readAppCatalog()
	appDownloads := map[string]string{}
	for _, e := range list.Entries {
		appDownloads[e.Application] = e.AppDownload
	}
	installed := map[string]bool{}
	states, err := readStates(ctx)
	switch {
	case errors.Is(err, errAppStatesNotServed):
	case err != nil:
		log.Printf("apps: the app states are unreadable: %v", err)
		page.Served = true
	default:
		page.Served = true
		updates := appIntegrationUpdates(p, ctx)
		for _, s := range states {
			if s.Application == "" || s.Title == "" {
				log.Printf("apps: a state record without a name or title is left out")
				continue
			}
			listed := listedApplication(s.Application)
			if installed[listed] || installed[s.Application] {
				log.Printf("apps: %s is listed once; its second record %s is left out", s.Title, s.Application)
				continue
			}
			installed[listed], installed[s.Application] = true, true
			page.Yours = append(page.Yours, withIntegrationUpdate(yourAppRow(s, appDownloads[listed]), s, updates))
		}
	}
	if err := listErr; err != nil {
		log.Printf("apps: the list of things to add is unreadable: %v", err)
		page.Unread = true
	} else {
		page.Listed = at.UnixMilli()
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
