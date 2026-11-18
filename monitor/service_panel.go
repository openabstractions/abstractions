package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	neturl "net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/listen"
	api "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	"github.com/openabstractions/abstraction-job/go/abstraction/job/recipes"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// A panel process retains its selected binding. Failed calls never select a
// different owner; starting a new process requires matching saved recovery data.
type servicePanel struct {
	directoryPicker func(context.Context) (string, error)
	windowTitle     string
	mu              sync.Mutex
	programRegistry panelProgramRegistry
	jobs            *client.Binding
	inventory       *client.JobInventoryClient
	history         api.HistoryWindow
	// appRequests are Setup's facts an uninstaller's removal is checked
	// against (application_install_records.go); the zero value reads this
	// account's Setup records.
	appRequests applicationRequestRecords
	// appActivity is the Activity record of what installers' requests did
	// (activity_app_requests.go); the zero value is this account's record.
	appActivity applicationActivityLog
	// permissionReview resolves personal feature proposals through the same
	// native account, inventory and Rights clients; tests provide inert owners.
	permissionReview          *permissionReviewSources
	permissionReviewMu        sync.Mutex
	permissionReviewActionMu  sync.Mutex
	permissionReviewNonce     string
	permissionReviewStarted   string
	permissionReviewDecisions map[permissionReviewContext]permissionReviewDecision
	// permissionReviewLinks is when each shown review stops accepting a
	// choice (ruling 31(b) of 2026-11-24), guarded by permissionReviewActionMu.
	permissionReviewLinks map[permissionReviewContext]time.Time
	// notifications reaches the notification and Rights services for the
	// Activity page's Notifications group; the zero value uses the runtime's.
	notifications panelNotifications
	setupJournal  *setup.Journal
	setupTransfer setup.Transfer
	setupActionMu sync.Mutex
	// setupNotices are the Setup page's reason and failure sentences
	// already logged (setup_notice.go).
	setupNoticeMu sync.Mutex
	setupNotices  map[string]bool
	// setupActions are the package steps running now (setup_actions.go).
	setupActionsMu    sync.Mutex
	setupActions      map[string]setupAction
	setupCancels      map[string]context.CancelFunc
	setupOutcomes     map[string]setupOutcome
	setupStepSeq      int
	modelController   setupModelController
	codingController  *setup.ModelController
	engineControllers map[setup.AppID]setupModelController
	// choiceControllers are the offered picture model plans' controllers,
	// keyed by plan ID; built on first use, set by tests.
	choiceControllers map[string]setupModelController
	modelProgressMu   sync.Mutex
	modelProgress     map[string]modelProgress
	setupFeatureCheck func() (setup.FeatureStatus, error)
	modelControllerMu sync.Mutex
	// setupApps is the applications@2 directory the Panel's Setup and Apps
	// pages call; tests set it.
	setupAppsMu sync.Mutex
	setupApps   setupApplications
	// packageRestarts tracks the host processes that were running when each integration changed.
	packageRestarts map[string][]uint32
	// ModelHost setup seams keep the guided local-model flow on the same
	// public commands and inventory client used by the installed Panel.
	modelHostOA           func(context.Context, ...string) ([]byte, error)
	modelHostProgramPaths func() (modelHostPrograms, error)
	// enginePackagesDir and enginePackageInstaller replace the engine
	// packages folder and the one engine installer.
	enginePackagesDir         func() (string, error)
	enginePackageInstaller    func(context.Context, setup.CatalogPackage) ([]byte, error)
	chatPackageRecordPath     string
	modelHostInventory        modelHostInventoryReader
	modelHostInventoryResolve func(context.Context, client.Requirements) (modelHostInventoryReader, error)
	modelHostFeatureCheck     func() (setup.FeatureStatus, error)
	// modelHostProgram is the OA program whose installation's engine
	// packages ModelHost Setup reads. Test seam: "" is this process.
	modelHostProgram string
	// stepModelFolder lists Setup's model folder store and its models for
	// the setup step; a test seam, nil reads ModelHost's saved root.
	stepModelFolder func(context.Context) (string, []modelHostChatModel, error)
	// log is the Panel's own logging.
	log panelLog
	// downloads is the Downloads page's operators (downloads_panel.go); nil
	// resolves them on the local runtime for each call. Tests set a fake.
	downloads downloadWork
}

func (p *servicePanel) binding(ctx context.Context) (client.Binding, *client.JobInventoryClient, api.HistoryWindow, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.jobs != nil {
		return *p.jobs, p.inventory, p.history, nil
	}
	inventory, err := panelMachine().ResolveJobInventory(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return client.Binding{}, nil, api.HistoryWindow{}, err
	}
	jobs, err := panelMachine().ResolveService(ctx, facade.JobAcceptanceContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return client.Binding{}, nil, api.HistoryWindow{}, err
	}
	history, err := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx).GetHistoryWindow()
	if err != nil {
		return client.Binding{}, nil, api.HistoryWindow{}, err
	}
	p.jobs, p.inventory, p.history = &jobs, inventory, history
	return jobs, inventory, history, nil
}
func panelJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
func panelError(w http.ResponseWriter, err error) {
	panelFail(w, err, http.StatusServiceUnavailable)
}
func (p *servicePanel) serveBinding(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := panelCall(r)
	defer cancel()
	jobs, _, h, err := p.binding(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, struct {
		Endpoint string            `json:"endpoint"`
		History  api.HistoryWindow `json:"history"`
	}{jobs.Reference().Endpoint, h})
}
func (p *servicePanel) serveInventory(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := panelCall(r)
	defer cancel()
	_, inventory, _, err := p.binding(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	page, err := inventory.WithContext(ctx).ListWork(r.URL.Query().Get("cursor"), 32)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, page)
}

type serviceAction struct {
	Action   string              `json:"action"`
	Endpoint string              `json:"endpoint"`
	Owner    string              `json:"owner"`
	Identity api.RequestIdentity `json:"identity"`
	URL      string              `json:"url"`
	Digest   string              `json:"digest"`
	Size     int64               `json:"size"`
}

func (p *servicePanel) act(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "POST required", 405)
		return
	}
	var action serviceAction
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&action); err != nil {
		http.Error(w, "invalid action", 400)
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "one action required", 400)
		return
	}
	if !slices.Contains([]string{"submit", "reconcile", "cancel", "observe"}, action.Action) {
		http.Error(w, "This action is unavailable: the panel offers submit, reconcile, cancel and observe.", 400)
		return
	}
	call := panelCall
	if action.Action == "observe" {
		// A read ends with the window.
		call = panelRead
	}
	ctx, cancel := call(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	jobs, _, h, err := p.binding(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	if action.Endpoint != jobs.Reference().Endpoint || action.Owner != h.LogicalOwner || action.Identity.HistoryEpoch != h.HistoryEpoch {
		http.Error(w, "saved operation belongs to another binding; do not resubmit to a new owner", 409)
		return
	}
	if action.Action != "observe" {
		p.logAction(ctx, action.Action, map[string]string{"request.key": action.Identity.Key})
	}
	var result any
	acceptance := api.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(ctx)
	switch action.Action {
	case "submit":
		spec := request.Encode(&request.Request{Artifact: request.Artifact{Digest: action.Digest, Size: action.Size}, Sources: []request.Source{{Scheme: "http", Locator: action.URL}}})
		result, err = acceptance.Submit(api.Submission{Identity: action.Identity, Kind: "download", Spec: spec})
	case "reconcile":
		result, err = acceptance.Reconcile(action.Identity)
	case "cancel":
		result, err = acceptance.CancelWork(action.Identity)
	case "observe":
		result, err = api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ObserveWork(action.Identity)
	}
	if err != nil {
		panelError(w, fmt.Errorf("operation outcome may be unresolved; retain this key and use Reconcile: %w", err))
		return
	}
	panelJSON(w, result)
}
func (p *servicePanel) result(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	jobs, _, h, err := p.binding(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	q := r.URL.Query()
	id := api.RequestIdentity{Key: q.Get("key"), HistoryEpoch: q.Get("epoch")}
	if q.Get("owner") != h.LogicalOwner || q.Get("endpoint") != jobs.Reference().Endpoint || id.HistoryEpoch != h.HistoryEpoch {
		http.Error(w, "saved operation binding differs", 409)
		return
	}
	first, err := api.NewOperationControlClient(jobs.Transport()).WithContext(ctx).ReadResult(id, 0, 65536)
	if err != nil {
		panelError(w, err)
		return
	}
	if first.Outcome != api.ResultOutcomeData || first.Chunk == nil {
		http.Error(w, "result: "+first.Outcome.String(), 409)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="operation-result.bin"`)
	w.Header().Set("Content-Length", strconv.FormatInt(first.Chunk.Total, 10))
	// The copy's many reads reuse verified connections to the runtime.
	transport := jobs.Transport()
	transport.Sessions = true
	if _, err = recipes.CopyResult(ctx, transport, recipes.CopyResultInput{Identity: id, Destination: w, Owner: h.LogicalOwner, Parallel: 16}); err != nil {
		panic(http.ErrAbortHandler)
	}
}
func (p *servicePanel) settings(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	ctx, cancel := panelCall(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	editor, err := panelMachine().ResolveConfigEditor(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	if r.Method == "GET" {
		value, err := editor.WithContext(ctx).ReadUser()
		if err != nil {
			panelError(w, err)
			return
		}
		panelJSON(w, value)
		return
	}
	var value configwire.UserSnapshot
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&value); err != nil {
		http.Error(w, "invalid settings", 400)
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "one settings replacement required", 400)
		return
	}
	p.logAction(ctx, "settings.replace", map[string]string{"settings.revision": value.Revision})
	result, err := editor.WithContext(ctx).ReplaceUser(value.Revision, value.Values)
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

// panelHTMLPage serves a keyed GET document at its own path and registers
// its page script.
func panelHTMLPage(key, active, title, fragment string) http.HandlerFunc {
	registerPanelPage(active, fragment)
	return panelDocumentGuard(key, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		//unchecked: a failed write means the client is already gone; there is no response left to recover
		_, _ = io.WriteString(w, panelPage(r, key, active, title, fragment))
	})
}

// pageOrAPI serves one path two ways, for the five paths that already carried
// a guarded JSON call before this page existed (rights, settings, logging,
// identity, explore) and now also carry a page of their own at that same
// path (task 2026-09-23, requirement 1: "the handlers stay"). Every one of
// those calls, including this very page's own fetch() calls, sends the
// X-Panel-Key header (guard's own requirement); a plain browser navigation —
// the nav pane's <a>, a reload, an address typed in — never does. That
// header's presence is what tells the two apart.
func pageOrAPI(key, active, title, fragment string, api http.HandlerFunc) http.HandlerFunc {
	page := panelHTMLPage(key, active, title, fragment)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Panel-Key") != "" {
			guard(key, api)(w, r)
			return
		}
		if r.Method != http.MethodGet {
			http.NotFound(w, r)
			return
		}
		page(w, r)
	}
}

// handler is the HTTP mode's handler: the routes behind the loopback
// boundary.
func (p *servicePanel) handler(key string) http.Handler {
	return serviceBrowserBoundary(p.routes(key))
}

// routes is every Panel route, shared by the HTTP mode (handler) and the
// native windows' resource mode (panel_resource.go). Neither boundary is
// part of it.
func (p *servicePanel) routes(key string) *http.ServeMux {
	mux := http.NewServeMux()
	status := panelHTMLPage(key, "status", "OpenAbstractions apps", servicePage)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		status(w, r)
	})
	mux.HandleFunc("/static/", servePanelStatic)
	mux.HandleFunc("/record-codecs/", servePanelRecordCodecs)
	mux.HandleFunc("/panel/page-error", guard(key, p.pageError))
	mux.HandleFunc("/binding", guard(key, p.serveBinding))
	mux.HandleFunc("/inventory", guard(key, p.serveInventory))
	mux.HandleFunc("/action", guard(key, p.act))
	mux.HandleFunc("/account-work", guard(key, p.accountWork))
	mux.HandleFunc("/notifications", guard(key, p.notificationsHandler))
	mux.HandleFunc("/notifications/act", guard(key, p.notificationsAct))
	mux.HandleFunc("/result", guard(key, p.result))
	mux.HandleFunc("/work", panelHTMLPage(key, "work", "OpenAbstractions activity", workPage))
	mux.HandleFunc("/downloads", panelHTMLPage(key, "downloads", "OpenAbstractions downloads", downloadsPage))
	mux.HandleFunc("/downloads/rows", guard(key, p.downloadsHandler))
	mux.HandleFunc("/models/free", guard(key, p.freeMemoryHandler))
	mux.HandleFunc("/catalog", panelHTMLPage(key, "catalog", "Catalog", catalogPage))
	mux.HandleFunc("/setup", panelHTMLPage(key, "setup", "OpenAbstractions Setup", setupPage))
	connectionPagesMoved(mux, key)
	for alias, target := range navAliases {
		mux.HandleFunc(alias, redirectAlias(target))
	}
	mux.HandleFunc("/setup/plan", guard(key, p.setupPlan))
	mux.HandleFunc("/setup/install", guard(key, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			p.setupInstallState(w, r)
			return
		}
		p.setupInstall(w, r)
	}))
	mux.HandleFunc("/setup/install/cancel", guard(key, p.setupInstallCancel))
	mux.HandleFunc("/setup/install/continue", guard(key, p.setupInstallContinue))
	mux.HandleFunc("/setup/install/failed", guard(key, p.setupInstallFailed))
	mux.HandleFunc("/setup/notice", guard(key, p.setupNotice))
	mux.HandleFunc("/setup/install/open", guard(key, p.setupInstallOpen))
	mux.HandleFunc("/setup/intent", guard(key, p.setupIntent))
	mux.HandleFunc("/setup/catalog", guard(key, p.setupCatalog))
	mux.HandleFunc("/setup/overview", guard(key, p.setupOverview))
	mux.HandleFunc("/setup/integrations", guard(key, p.setupIntegrationsView))
	mux.HandleFunc("/setup/state", guard(key, p.setupState))
	mux.HandleFunc("/setup/advance", guard(key, p.setupAdvance))
	mux.HandleFunc("/setup/advance-next", guard(key, p.setupAdvanceNext))
	mux.HandleFunc("/setup/retry", guard(key, p.setupRetry))
	mux.HandleFunc("/setup/recover", guard(key, p.setupRecover))
	mux.HandleFunc("/setup/settle-removal", guard(key, p.setupSettleRemoval))
	mux.HandleFunc("/setup/cancel-step", guard(key, p.setupCancelStep))
	mux.HandleFunc("/setup/feature", guard(key, p.setupFeatureStatus))
	mux.HandleFunc("/setup/feature/add", guard(key, p.setupAddFeature))
	mux.HandleFunc("/setup/model", guard(key, p.setupModelStatus))
	mux.HandleFunc("/setup/model/start", guard(key, func(w http.ResponseWriter, r *http.Request) { p.setupModelAction(w, r, "start") }))
	mux.HandleFunc("/setup/model/advance", guard(key, func(w http.ResponseWriter, r *http.Request) { p.setupModelAction(w, r, "advance") }))
	mux.HandleFunc("/setup/model/retry", guard(key, func(w http.ResponseWriter, r *http.Request) { p.setupModelAction(w, r, "retry") }))
	mux.HandleFunc("/setup/model/configure", guard(key, func(w http.ResponseWriter, r *http.Request) { p.setupModelAction(w, r, "configure") }))
	mux.HandleFunc("/setup/model/reconcile", guard(key, func(w http.ResponseWriter, r *http.Request) { p.setupModelAction(w, r, "reconcile") }))
	mux.HandleFunc("/setup/engine/remove", guard(key, p.setupRemoveEngine))
	mux.HandleFunc("/setup/modelhost/chat", guard(key, p.setupModelHostChat))
	mux.HandleFunc("/setup/modelhost/coding", guard(key, p.setupCodingModel))
	mux.HandleFunc("/setup/modelhost/coding-other", guard(key, p.setupOtherCodingModels))
	mux.HandleFunc("/setup/step", guard(key, p.setupStepState))
	mux.HandleFunc("/setup/modelhost/feature/add", guard(key, p.setupModelHostFeatureAdd))
	mux.HandleFunc("/setup/modelhost/engine/bundled", guard(key, p.setupModelHostBundledEngine))
	mux.HandleFunc("/setup/modelhost/root/preview", guard(key, p.setupModelHostRootPreview))
	mux.HandleFunc("/setup/modelhost/root", guard(key, p.setupModelHostRootRegister))
	mux.HandleFunc("/setup/modelhost/unhost", guard(key, p.setupModelHostUnhost))
	mux.HandleFunc("/settings", pageOrAPI(key, "settings", "OpenAbstractions settings", settingsPage, p.settings))
	mux.HandleFunc("/settings/observe", guard(key, p.observeSettings))
	mux.HandleFunc("/settings/typed", guard(key, p.typedSettings))
	mux.HandleFunc("/settings/archive", guard(key, p.settingsArchive))
	mux.HandleFunc("/settings/archive/folder", guard(key, p.inferenceFolder))
	mux.HandleFunc("/questions", apiOrPage(key, p.questions, "/rights"))
	mux.HandleFunc("/choices", guard(key, p.choices))
	mux.HandleFunc("/rights/requests", guard(key, p.permissions))
	mux.HandleFunc("/rights", pageOrAPI(key, "rights", "OpenAbstractions requests and permissions", rightsPage, p.rights))
	p.permissionReviewRoutes(mux, key)
	mux.HandleFunc("/rights/observe", guard(key, p.observeRights))
	mux.HandleFunc("/rights/defaults", guard(key, p.rightsDefaults))
	mux.HandleFunc("/rights/message-tools", guard(key, p.rightsMessageTools))
	mux.HandleFunc("/rights/message-interrupt", guard(key, p.rightsMessageInterrupt))
	mux.HandleFunc("/rights/delegation", guard(key, p.questionDelegation))
	mux.HandleFunc("/rights/assistant", guard(key, p.assistant))
	mux.HandleFunc("/rights/answered", guard(key, p.answered))
	p.activityRoutes(mux, key)
	mux.HandleFunc("/credentials-page", panelHTMLPage(key, "credentials", "OpenAbstractions credentials", credentialsPage))
	mux.HandleFunc("/credentials", guard(key, p.credentials))
	mux.HandleFunc("/connect", guard(key, p.connectService))
	mux.HandleFunc("/runtime", guard(key, serveReadiness))
	p.applicationRoutes(mux, key)
	p.appRemovedRoutes(mux, key)
	mux.HandleFunc("/logging", apiOrPage(key, p.logging, "/settings"))
	mux.HandleFunc("/logging/package", guard(key, p.loggingPackage))
	mux.HandleFunc("/logs", panelHTMLPage(key, "logs", "OpenAbstractions logs", logsPage))
	mux.HandleFunc("/logs/view", guard(key, p.logsView))
	mux.HandleFunc("/identity", apiOrPage(key, p.identity, "/settings"))
	mux.HandleFunc("/explore", apiOrPage(key, p.explore, "/settings"))
	p.inferenceRoutes(mux, key)
	p.registryRoutes(mux, key)
	p.machinesRoutes(mux, key)
	mux.HandleFunc("/apps/registrations", guard(key, p.appsRegistrations))
	mux.HandleFunc("/apps/rows", guard(key, p.appsRows))
	// Try again on a row whose integration update did not finish.
	mux.HandleFunc("/apps/integration-update", integrationUpdateRoute(key, integrationUpdater{pending: p.integrationUpdatePending, update: p.updateIntegrations, wait: p.waitIntegrationApps}))
	p.appPageRoutes(mux, key)
	p.cardRoutes(mux, key)
	p.storageRoutes(mux, key)
	p.navRoutes(mux, key)
	return mux
}

type panelStartPage struct {
	path        string
	windowTitle string
	// application is the registered name an agent:<app> page names; the
	// Panel resolves it through the directory before it binds (PANEL-P1).
	application string
	// name is the page name this run was asked for.
	name string
}

// panelAccount is the runtime's observation of this Panel's native IPC
// caller's account, or "" when the runtime did not name it. The browser
// cannot select another account.
func panelAccount(ctx context.Context) string {
	observed, err := panelMachine().ObserveCaller(ctx)
	if err != nil || observed.Outcome != fwire.CallerOutcomeObserved || observed.Account == "" {
		return ""
	}
	return observed.Account
}

// parsePanelStartPage deliberately accepts a small set of semantic page names.
// Callers cannot choose an arbitrary path or URL for this keyed local server.
func parsePanelStartPage(name string) (panelStartPage, error) {
	if application, ok := strings.CutPrefix(name, "agent:"); ok {
		if !validApplicationName(application) {
			return panelStartPage{}, errors.New("an app page requires a registered application name")
		}
		// The name opens the app's page, whose Turn on connects it.
		return panelStartPage{path: "/app/" + neturl.PathEscape(application), windowTitle: "OpenAbstractions Panel", application: application}, nil
	}
	switch name {
	case "overview":
		// /start opens Get started while setup is unfinished, then Apps
		// (panel_nav.go, landingPath).
		return panelStartPage{path: "/start", windowTitle: "OpenAbstractions Panel"}, nil
	case "questions":
		return panelStartPage{path: "/rights", windowTitle: "OpenAbstractions Panel"}, nil
	case "permission-review":
		return panelStartPage{path: "/permission-review", windowTitle: "OpenAbstractions Panel"}, nil
	case "credentials":
		return panelStartPage{path: "/credentials-page", windowTitle: "OpenAbstractions Panel"}, nil
	case "setup":
		return panelStartPage{path: "/setup", windowTitle: "OpenAbstractions Panel"}, nil
	case "activity":
		return panelStartPage{path: "/work", windowTitle: "OpenAbstractions Panel"}, nil
	case "register-application", "remove-application":
		// An installer's request run applies its request and opens no
		// window (application_native.go); a page named for it opens Apps.
		return panelStartPage{path: "/", windowTitle: "OpenAbstractions Panel"}, nil
	default:
		return panelStartPage{}, fmt.Errorf("unknown Panel page %q; choose overview, questions, credentials, setup, activity or agent:<application>", name)
	}
}

func keyedPanelURL(address, path, key string) string {
	u := neturl.URL{Scheme: "http", Host: address, Path: path}
	query := u.Query()
	query.Set("k", key)
	u.RawQuery = query.Encode()
	return u.String()
}

// announcePanelURL prints this run's keyed URL unless quiet. A run an
// application's installer started is always quiet: the installer owns this
// process's stdout, and the key in the URL would let it confirm its own
// registration without the person's click.
func announcePanelURL(out io.Writer, panelURL string, quiet bool, request applicationStart) error {
	return writePanelURL(out, panelURL, quiet || request != (applicationStart{}))
}

func writePanelURL(out io.Writer, panelURL string, quiet bool) error {
	if quiet {
		return nil
	}
	_, err := fmt.Fprintln(out, "service control panel:", panelURL)
	return err
}

// panelRun is one Panel run before it is served: the panel, this run's key
// and its start page. The HTTP mode binds it to a loopback listener
// (bindPanelPage); a native window serves it as resources (resources).
type panelRun struct {
	panel *servicePanel
	key   string
	start panelStartPage
	owned *panelOwnedWindow
}

func newPanelRun(ctx context.Context, pageName string) (*panelRun, error) {
	startPage, err := parsePanelStartPage(pageName)
	if err != nil {
		return nil, err
	}
	startPage.name = pageName
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	panel := newStartPanel(startPage.windowTitle)
	if startPage.application != "" {
		if err := panel.requireRegisteredStartApplication(ctx, startPage.application); err != nil {
			return nil, err
		}
	}
	useArchiveSetting()
	return &panelRun{panel: panel, key: mint(), start: startPage}, nil
}

// Interrupt can stop the directory lookup during launch. Once the Panel opens,
// the process uses its normal signal handling.
func newPanelRunForLaunch(pageName string) (*panelRun, error) {
	startup, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return newPanelRun(startup, pageName)
}

// newStartPanel makes the panel one Panel run serves. A test supplies one
// that holds its directory fixture.
var newStartPanel = func(windowTitle string) *servicePanel {
	return &servicePanel{windowTitle: windowTitle}
}

// requireRegisteredStartApplication refuses an agent:<app> start page whose
// name the directory answers without (PANEL-P1). It reads the directory the
// app page reads. A directory that cannot answer proves no absence: the
// Panel opens the page, which says the list is unavailable, and logs why.
func (p *servicePanel) requireRegisteredStartApplication(ctx context.Context, name string) error {
	lookup := ctx
	if _, bounded := ctx.Deadline(); !bounded {
		// Share one IPC default budget across the entire directory lookup.
		var cancel context.CancelFunc
		lookup, cancel = context.WithTimeout(ctx, listen.DefaultFrameTimeout)
		defer cancel()
	}
	_, entry, readable, err := p.appPageApplications(lookup, name)
	if err := ctx.Err(); err != nil {
		return err
	}
	switch {
	case entry != nil:
		return nil
	case err != nil || !readable:
		slog.Warn("panel start page agent:{app}: the application directory did not answer; opening the page without a check: {cause}", "component", "panel", "app", name, "cause", err)
		return nil
	default:
		return fmt.Errorf("unknown Panel page %q: no registered application is named %q", "agent:"+name, name)
	}
}

// resources serves this run in process under origin, and the keyed start
// URL a native window opens. Nothing listens.
func (run *panelRun) resources(origin string) (*panelResources, string) {
	u, err := neturl.Parse(origin)
	if err != nil {
		u = &neturl.URL{}
	}
	u.Path = run.start.path
	query := neturl.Values{}
	query.Set("k", run.key)
	u.RawQuery = query.Encode()
	var routes http.Handler = run.panel.routes(run.key)
	if run.owned != nil {
		routes = run.owned.routes(run.key, routes)
		u.Path = "/native-host/shell"
	}
	return newPanelResources(origin, routes), withStartOperation(u.String(), run.start)
}

// panelListen is net.Listen. Tests replace it to prove that a native window's
// resource mode binds no listener.
var panelListen = net.Listen

func (run *panelRun) bindPage(address string, transfer *setup.PublicTransfer) (p *servicePanel, server *http.Server, listener net.Listener, url string, err error) {
	if transfer != nil {
		run.panel.setupTransfer = transfer
	}
	hostname, _, err := net.SplitHostPort(address)
	if err != nil || !loopback(hostname) {
		return nil, nil, nil, "", errors.New("service panel requires a loopback address")
	}
	listener, err = panelListen("tcp", address)
	if err != nil {
		return nil, nil, nil, "", err
	}
	server = &http.Server{Handler: run.panel.handler(run.key), ReadHeaderTimeout: 5 * time.Second}
	url = withStartOperation(keyedPanelURL(listener.Addr().String(), run.start.path, run.key), run.start)
	return run.panel, server, listener, url, nil
}

// startOperation is the operation the Activity page opens at, from
// -operation; a notification's Open Activity action sets it (ASK-N1).
var startOperation string

// withStartOperation adds that operation to an Activity start URL.
func withStartOperation(url string, start panelStartPage) string {
	if start.path != "/work" || startOperation == "" {
		return url
	}
	return url + "&operation=" + neturl.QueryEscape(startOperation)
}

// panelWindowAnnouncement is the readiness line's value for a native window:
// it opened, and there is no URL to visit.
const panelWindowAnnouncement = "window"

// errPanelDeveloperUnavailable refuses the developer page in a build made
// without it.
var errPanelDeveloperUnavailable = errors.New("developer HTTP mode is unavailable in the release Panel; it is in builds made with -tags paneldev")

func runServicePanel(address string, open, native bool, pageName string, quiet bool, request applicationStart) error {
	return runServicePanelWithSetupTransfer(address, open, native, pageName, quiet, request, nil)
}

func runServicePanelWithSetupTransfer(address string, open, native bool, pageName string, quiet bool, request applicationStart, transfer *setup.PublicTransfer) error {
	if !native && !panelDeveloperAvailable {
		return errPanelDeveloperUnavailable
	}
	if transfer != nil && (native || open || request != (applicationStart{})) {
		return errors.New("qualification transport requires developer HTTP mode without automatic opening or application actions")
	}
	if transfer == nil {
		// The download service copies archive files into its own work now.
		setup.RemoveArchiveSpool()
	}
	// Apply the developer page's runtime guard before its directory lookup.
	guardLoopbackPage(native)
	run, err := newPanelRunForLaunch(pageName)
	if err != nil {
		return err
	}
	if native {
		// The native window is served as resources and binds nothing
		// (panel_resource.go). The loopback HTTP below is the developer and
		// automation mode, -native=false.
		// An interrupt ends the process and every click still running.
		interrupted, stopInterrupt := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stopInterrupt()
		// A normal return stops the interrupt context too; that end keeps
		// panelLifetime running.
		stopEnding := context.AfterFunc(interrupted, endPanelLifetime)
		defer stopEnding()
		endPanelOnSessionEnd()
		err := runResourceWindow(run, quiet)
		waitPanelClicks()
		return err
	}
	return runDeveloperPanel(run, address, open, quiet, request, transfer)
}

// The browser UI accepts its loopback host and same-origin requests only.
// The existing per-run bearer key remains required at each capability handler.
func serviceBrowserBoundary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hostname, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			hostname = r.Host
		}
		if hostname != "localhost" && !loopback(hostname) {
			http.Error(w, "loopback Host required", 403)
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			parsed, err := neturl.Parse(origin)
			if err != nil || parsed.Scheme != "http" || !strings.EqualFold(parsed.Host, r.Host) || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
				http.Error(w, "same Origin required", 403)
				return
			}
		}
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

type panelPageError struct {
	Page  string `json:"page"`
	Call  string `json:"call"`
	Cause string `json:"cause"`
}

// pageError records one error a Panel page caught, naming the page, the call
// and the cause in one log line.
func (p *servicePanel) pageError(w http.ResponseWriter, r *http.Request) {
	var report panelPageError
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil || r.Method != http.MethodPost || len(report.Page) > 256 || len(report.Call) > 512 || len(report.Cause) > 512 || report.Page == "" || strings.ContainsAny(report.Page+report.Call+report.Cause, "\r\n") {
		http.Error(w, "invalid page error report", http.StatusBadRequest)
		return
	}
	slog.Warn("a Panel page reported a failed call", "component", "panel", "page", report.Page, "call", report.Call, "cause", report.Cause)
	_ = p.log.record(r.Context(), slog.LevelWarn, "panel page error", map[string]string{"panel.page": report.Page, "panel.call": report.Call, "panel.cause": report.Cause})
	w.WriteHeader(http.StatusNoContent)
}
