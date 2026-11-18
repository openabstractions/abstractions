package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	appservice "github.com/openabstractions/abstraction-facade/go/service/applications"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// The app page (research/panel-redesign/SPEC.md §4, S2): one registered
// application at /app/<registered name>, opened from a row of the Apps
// list. It is generic: every word it shows about the app comes from the
// app's registry entry, escaped as untrusted text, and nothing here names an
// app. Sections: Models it uses, Permissions, Answering for you (only while
// the app is the assistant), Recent activity, Start and Remove.

// appPagePrefix is the path every app page and its two actions live under.
const appPagePrefix = "/app/"

// appPageEntry finds the registered entry named name. readable is false when
// the Panel cannot list the registry.
func appPageEntry(ctx context.Context, apps setupApplications, name string) (entry *fwire.ApplicationEntry, readable bool) {
	entry, err := appPageObserve(ctx, apps, name)
	return entry, err == nil
}

// appPageObserve is appPageEntry with the reason a read failed.
func appPageObserve(ctx context.Context, apps setupApplications, name string) (*fwire.ApplicationEntry, error) {
	page, err := apps.Observe(ctx, "", 0)
	if err != nil {
		return nil, err
	}
	if page.Outcome != fwire.ApplicationOutcomePage {
		return nil, errors.New("outcome " + page.Outcome.String())
	}
	return appPageListed(page, name), nil
}

// appPageListed finds the local entry named name on page.
func appPageListed(page fwire.ApplicationPage, name string) *fwire.ApplicationEntry {
	for _, listed := range page.Applications {
		if listed.Descriptor.Name == name && listed.Scope == fwire.ScopeLocal {
			found := listed
			return &found
		}
	}
	return nil
}

// appPageNative is the native applications@3 owner the app page asks first;
// a test replaces it.
var appPageNative = func(p *servicePanel, ctx context.Context, name string) (setupApplications, error) {
	return p.nativeApplicationsForPanel(ctx, name)
}

// appPageApplications finds the entry named name and the client that acts on
// it. An app registered through its signed manifest is read, started and
// removed through the native applications@3 owner. Every other entry comes
// from the directory the Apps list reads (applications@2), so each row of
// Apps opens its own page. Absence is readable only after both owners answered
// a current page; a stale or unavailable owner cannot prove removal. err is
// set when the applications@2 directory cannot be resolved.
func (p *servicePanel) appPageApplications(ctx context.Context, name string) (apps setupApplications, entry *fwire.ApplicationEntry, readable bool, err error) {
	started := time.Now()
	native, nativeErr := appPageNative(p, ctx, name)
	if nativeErr == nil {
		var found *fwire.ApplicationEntry
		found, nativeErr = appPageObserve(ctx, native, name)
		if found != nil {
			return native, found, true, nil
		}
		if nativeErr == nil {
			slog.Info("{app}: the applications@3 read lists no such app; the page reads applications@2", "component", "app page", "app", name)
		}
	}
	if nativeErr != nil {
		slog.Warn("{app}: the applications@3 read failed after {duration}: {cause}", "component", "app page", "app", name, "duration", time.Since(started).Round(time.Millisecond), "cause", nativeErr)
	}
	directory, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		slog.Warn("{app}: the applications@2 directory is unavailable after {duration}: {cause}", "component", "app page", "app", name, "duration", time.Since(started).Round(time.Millisecond), "cause", err)
		return nil, nil, false, err
	}
	entry, directoryErr := appPageObserve(ctx, directory, name)
	if directoryErr != nil {
		slog.Warn("{app}: the applications@2 read failed after {duration}: {cause}", "component", "app page", "app", name, "duration", time.Since(started).Round(time.Millisecond), "cause", directoryErr)
	}
	readable = directoryErr == nil && (entry != nil || nativeErr == nil)
	return directory, entry, readable, nil
}

// appPageTitle is the name the page shows for an entry; the applications
// service owns the rule (appservice.DisplayTitle).
func appPageTitle(d fwire.ApplicationDescriptor) string {
	facts := integrations.TitleFactsOf(d, registeredDescriptors(), titlePublishers.Refresh)
	if facts.Integration != "" && !integrationImageVouched(d.Program) {
		facts.Integration = ""
	}
	return appservice.DisplayTitle(d, facts)
}

// titlePublishers holds the verified signers of programs whose titles hold
// a platform mark, verified again when a file's stamp changes.
var titlePublishers appservice.PublisherCache

// shownAppTitle is appPageTitle for an app's title, empty when the title is
// blank. A program left empty is the registered app's of that name; an app
// with none reads by its name where its file name would stand.
func shownAppTitle(name, title, program string) string {
	if strings.TrimSpace(title) == "" {
		return ""
	}
	if program == "" {
		for _, d := range registeredDescriptors() {
			if d.Name == name {
				program = d.Program
				break
			}
		}
	}
	if program == "" {
		program = name
	}
	return appPageTitle(fwire.ApplicationDescriptor{Name: name, Title: title, Program: program})
}

// appEntryTitle is the one name of a registered entry wherever a person reads
// it (Apps, the app page, prompts, card holders, choosers): appPageTitle.
func appEntryTitle(entry fwire.ApplicationEntry) string {
	return appPageTitle(entry.Descriptor)
}

// appPageRoutes serves /app/<name> (the page), /app/<name>/start,
// /app/<name>/remove, /app/<name>/facts (app_facts.go) and the declared
// sections' routes (app_sections.go). The prefix differs from /apps/registrations, the Apps
// list's own data, so every registered name has a page.
func (p *servicePanel) appPageRoutes(mux *http.ServeMux, key string) {
	mux.HandleFunc(appPagePrefix, func(w http.ResponseWriter, r *http.Request) {
		rest := strings.TrimPrefix(r.URL.Path, appPagePrefix)
		name, action, _ := strings.Cut(rest, "/")
		if !validApplicationName(name) {
			http.NotFound(w, r)
			return
		}
		switch action {
		case "":
			p.appPage(key, name)(w, r)
		case "start":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appStart(w, r, name) })(w, r)
		case "remove":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appRemove(w, r, name) })(w, r)
		case "connect":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appConnect(w, r, name) })(w, r)
		case "command-rights":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appCommandRights(w, r, name, key) })(w, r)
		case "stop":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appStop(w, r, name) })(w, r)
		case "box":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appBoxSet(w, r, name) })(w, r)
		case "icon":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appIcon(w, r, name) })(w, r)
		case "facts":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appFacts(w, r, name) })(w, r)
		// Declared Panel sections (app_sections.go).
		case "sections":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appSectionsView(w, r, key, name) })(w, r)
		case "section-follow":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appSectionFollow(w, r, name) })(w, r)
		case "command":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appSectionCommand(w, r, name) })(w, r)
		case "setting":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appSectionSetting(w, r, name) })(w, r)
		case "folder":
			guard(key, func(w http.ResponseWriter, r *http.Request) { p.appSectionFolder(w, r, name) })(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

// appPage renders one app's page with its registry entry read on the
// server, so the page shows the app on arrival.
func (p *servicePanel) appPage(key, name string) http.HandlerFunc {
	return panelDocumentGuard(key, func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := panelCall(r)
		defer cancel()
		apps, entry, readable, _ := p.appPageApplications(ctx, name)
		if entry == nil {
			if off := appPageTurnedOff(ctx, name); off != nil {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				//unchecked: a failed write means the client is already gone; there is no response left to recover
				_, _ = io.WriteString(w, panelPage(r, key, "status", "", appOffPageFragment(key, panelSkin(r), *off)))
				return
			}
		}
		account := ""
		var box *applications.ApplicationBox
		sections, notice, summary := "", "", ""
		if entry != nil {
			account = panelAccount(ctx)
			box = appBoxRead(ctx, appBoxName(name))
			sections = appSectionsPlaceholder(name)
			notice = p.appIntegrationLine(ctx, name, appEntryTitle(*entry))
			if native, ok := apps.(*nativeApplications); ok && native.manifest != nil {
				summary = strings.TrimSpace(native.manifest.Description)
			}
			native, ok := apps.(*nativeApplications)
			connect := ""
			if ok {
				connect = appConnectGroup(native, p.programTitler(ctx))
			}
			if connect != "" {
				sections = connect + p.appCommandRightsGroup(ctx, native) + sections
			} else {
				if ok {
					sections = p.appCommandRightsGroup(ctx, native) + sections
				}
				sections = appAgentConnectGroup(name, appEntryTitle(*entry)) + sections
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		//unchecked: a failed write means the client is already gone; there is no response left to recover
		_, _ = io.WriteString(w, panelPage(r, key, "status", "", appPageFragment(key, panelSkin(r), name, entry, readable, account, box, sections, notice, summary)))
	})
}

// appPageFragment is the page for one entry. skin decides the document
// title: the breadcrumb "Apps › <name>" on Windows and the web, the app's
// name alone on macOS, whose toolbar carries the Back button (SPEC §4).
// sections is the app's declared Panel sections (app_sections.go), shown
// after the Running group. notice is the line for an integration too old
// for this OpenAbstractions, shown in the state box above the permissions.
func appPageFragment(key, skin, name string, entry *fwire.ApplicationEntry, readable bool, account string, box *applications.ApplicationBox, sections, notice, summary string) string {
	e := html.EscapeString
	keyed := func(path string, query url.Values) string {
		if query == nil {
			query = url.Values{}
		}
		query.Set("k", key)
		return path + "?" + query.Encode()
	}
	title := "App"
	if entry != nil {
		title = appEntryTitle(*entry)
	}
	documentTitle := "Apps › " + title
	if skin == "macos" {
		documentTitle = title
	}
	// Open is the app's primary action, at the head's end like an app's
	// page in Windows Settings (coordinator, 2026-11-09): Open for an app
	// with a declared open verb, Running while it runs, nothing otherwise.
	// The person's press is their consent; the runtime's owned launch owns
	// the start.
	action := ""
	if entry != nil && entry.Descriptor.Activation != nil {
		if len(entry.Instances) > 0 {
			action = `<div class="oa-pagehead-action"><button id="app-open" data-status="app-open-status" disabled>Running</button></div>`
		} else {
			action = `<div class="oa-pagehead-action"><button id="app-open" class="oa-primary" data-status="app-open-status">Open</button></div>`
		}
	}
	// The page calls oaReady once its first reads finish (data-ready-owner).
	// The head is the app's tile, its name and, under it, the one line from
	// its manifest that says what it does. The switch at its end turns the
	// whole app on or off; the state read shows it.
	appSwitch := `<span class="oa-row-control app-switch" id="app-switch-wrap" hidden><input type="checkbox" class="switch" id="app-switch" aria-label="` + e(title) + `"></span>`
	if action == "" {
		action = `<div class="oa-pagehead-action">` + appSwitch + `</div>`
	} else {
		action = strings.Replace(action, `</div>`, appSwitch+`</div>`, 1)
	}
	summaryLine := ""
	if summary != "" {
		summaryLine = `<p class="oa-row-caption app-summary" id="app-summary">` + e(summary) + `</p>`
	}
	head := `<a class="app-back" href="` + e(keyed("/", nil)) + `">‹ Apps</a><div id="app-head"><header class="oa-pagehead" data-ready-owner="page"><span class="app-tile app-tile-head" id="app-tile" aria-hidden="true">` + e(appTileLetter(title)) + `</span><div class="oa-pagehead-text"><h1 class="oa-pagehead-title">` + e(title) + `</h1>` + summaryLine + `</div>` + action + `</header></div>`
	setTitle := `<script>document.title=` + jsString(documentTitle) + `;</script>`
	back := oaRowNav("All apps", "", keyed("/", nil))
	if entry == nil {
		missing := oaEmpty("This app is no longer registered.")
		if !readable {
			// While OpenAbstractions is down the banner says so once.
			missing = runtimeEcho(oaEmpty("The list of apps is unavailable right now."))
		}
		return setTitle + strings.Replace(head, ` data-ready-owner="page"`, "", 1) + oaGroup("app-missing", "This app", "", missing, back)
	}
	d := entry.Descriptor
	subject := appsRegistrationSubject(account, d.Program)
	subjectAccount, subjectProgram := "", d.Program
	if subject != nil {
		subjectAccount, subjectProgram = subject.Account, subject.Program
	}
	// data-defaults is the Permissions page's "Defaults for all apps" group,
	// where a default's own switch lives.
	data := `<div id="app-page" hidden data-name="` + e(d.Name) + `" data-title="` + e(title) + `" data-shown="` + e(applicationDigest(&d)) +
		`" data-defaults="` + e(keyed("/rights", nil)+"#defaults") + `"></div>`

	permissionsQuery := url.Values{"program": {subjectProgram}}
	if subjectAccount != "" {
		permissionsQuery.Set("account", subjectAccount)
	}
	// Models it uses stays hidden until the facts show an inference need
	// (P-J1a): a model call, or a permission or default for an inference
	// action. An app without one shows no model line.
	models := strings.Replace(oaGroup("app-models", "Models it uses", "Models this app called recently.",
		oaStatus("app-models-status"), `<div id="app-models-list"></div>`,
		oaRowNav("Choose models", "", keyed("/inference", nil))), `<section id="app-models" class="oa-group">`, `<section id="app-models" class="oa-group" hidden>`, 1)
	// Permissions: one row per permission with its switch, then All
	// permissions. While the app is off or not turned on yet the same
	// permissions show as a plain list without switches (appPermissionsPlain).
	permissions := strings.Replace(oaGroup("app-permissions", "Permissions used by this app", "",
		oaStatus("app-permissions-status"), `<div id="app-permissions-list"></div>`, `<ul class="oa-row app-permissions-plain" id="app-permissions-plain" hidden></ul>`,
		`<div id="app-permissions-all">`+oaRowNav("All permissions", "", keyed("/rights", permissionsQuery)+"#rights-section")+`</div>`), `<h2>`, `<h2 id="app-permissions-heading">`, 1)
	notAllowed := strings.Replace(oaGroup("app-not-allowed", "Not allowed yet", title+" asks for these when it first needs them.",
		`<div id="app-not-allowed-list"></div>`), `class="oa-group"`, `class="oa-group" hidden`, 1)
	// Urgent messages: one switch per other agent, shown only on an agent
	// app's page (rightsMessageInterrupt).
	interrupt := strings.Replace(oaGroup("app-interrupt", "Urgent messages", "Off by default. An urgent message from an agent you turn on here ends "+title+"'s running step.",
		oaStatus("app-interrupt-status"), `<div id="app-interrupt-list"></div>`), `class="oa-group"`, `class="oa-group" hidden`, 1)
	answering := strings.Replace(oaGroup("app-answering", "Answering for you", "This app answers routine questions from your apps.",
		oaRow(answerQuestionsLabel, "", `<button id="app-answering-revoke">Revoke answering access</button>`, "app-answering-status"),
		`<div id="app-answered-list"></div>`), `class="oa-group"`, `class="oa-group" hidden`, 1)
	// Recent activity is the app's newest event and a link to Activity. It
	// shows only when the app has done something.
	activity := strings.Replace(oaGroup("app-activity", "Recent activity", "",
		`<div id="app-activity-list" data-all="`+e(keyed("/work", nil))+`"></div>`), `class="oa-group"`, `class="oa-group" hidden`, 1)
	// About is one row: the integration package, its version, its install
	// day and the app's own version, with Uninstall in Windows Settings once
	// the state read shows an installed integration.
	uninstall := ""
	if skin == "windows" {
		uninstall = `<a id="app-about-uninstall" class="app-about-uninstall" href="` + e(windowsAppsSettings) + `" hidden>Uninstall in Windows Settings ›</a>`
	}
	about := strings.Replace(oaGroup("app-about", "About", "",
		strings.Replace(aboutRow("app-about-integration", appPackageTitle(name, title)), `<div class="oa-row-control"></div>`, `<div class="oa-row-control">`+uninstall+`</div>`, 1)), `class="oa-group"`, `class="oa-group" hidden`, 1)
	// An app OpenAbstractions opens has Open in the head and its sentence
	// under it; any other app keeps its own start guidance.
	opened, start := "", ""
	switch {
	case d.Activation != nil:
		opened = oaStatusLine("app-open-status", false) + `<p class="oa-status" id="app-open-next-line" hidden><a id="app-open-next" href="#">Show its setup</a></p>`
	case strings.TrimSpace(d.StartGuidance) != "":
		start = oaGroup("app-start-section", "Start", "", oaRow("Start "+title, d.StartGuidance, "", ""))
	}
	// A server OpenAbstractions started for an app shows while it runs, with
	// Stop when its manifest declares a starter-only stop (app_started.go).
	running := strings.Replace(oaGroup("app-started", "Running", "",
		strings.Replace(oaRow("", "", `<button id="app-started-stop">Stop</button>`, "app-started-status"), `<span class="oa-row-label">`, `<span class="oa-row-label" id="app-started-line">`, 1)),
		`class="oa-group"`, `class="oa-group" hidden`, 1)
	// Remove shows for an app the runtime reports no state for; the switch
	// in the head takes its place once the state read finds the app.
	remove := oaRow("Remove from OpenAbstractions", "Its files stay until its uninstaller removes them.",
		`<button id="app-remove">Remove…</button>`, "app-remove-status")
	// The box above the permissions says what keeps the app from working:
	// turned off, not turned on yet, a restart, a fault. It stays hidden while
	// the app works. notice is the server's own line, an integration too old
	// for this OpenAbstractions; the state read may replace it.
	stateHidden := ` hidden`
	if notice != "" {
		stateHidden = ""
	}
	state := `<section id="app-state" class="oa-group" data-notice="` + e(notice) + `"` + stateHidden + `><div class="oa-row"><div class="oa-row-text"><span class="oa-row-label" id="app-state-line">` + e(notice) +
		`</span><span class="oa-row-caption" id="app-state-caption" hidden></span></div><div class="oa-row-control"><button id="app-state-button" hidden></button></div>` +
		oaStatusLine("app-state-status", false) + `</div></section>`
	return setTitle + head + opened + data + state + running + sections + permissions + models + notAllowed + appBoxGroup(appBoxName(name), title, box) + interrupt + answering + activity + about +
		start +
		oaGroup("app-remove-section", "Remove", "", remove) +
		`<script>` + serviceCommonScript + appTileScript + appPageScript + appStateScript + appCommandRightsScript + appBoxScript + appSectionsScript + `</script>`
}

// appPackageTitle is the installed integration package's own title, from
// the integration list, for the integration and for its helper, whatever
// the app calls itself.
func appPackageTitle(name, title string) string {
	if e, ok := integrations.Named(name); ok {
		return "OpenAbstractions for " + e.Title
	}
	if e, ok := integrations.ForHelper(name); ok {
		return "OpenAbstractions for " + e.Title
	}
	return "OpenAbstractions for " + integratedApp(title)
}

// aboutRow is one About row whose caption the state read fills.
func aboutRow(id, label string) string {
	return `<div class="oa-row" id="` + id + `-row" hidden><div class="oa-row-text"><span class="oa-row-label">` + html.EscapeString(label) +
		`</span><span class="oa-row-caption" id="` + id + `"></span></div><div class="oa-row-control"></div></div>`
}

// jsString is s as a JavaScript string literal safe inside a script element:
// encoding/json escapes <, >, & and the two line separators.
func jsString(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

// appPageScript fills the app page from /app/<name>/facts (app_facts.go),
// which the server filters by program identity: this app's model calls, its
// saved permissions and whether it answers for the person. Answers it gave
// come from /rights/answered?app=<name>. Edits go through the existing
// /rights and /rights/assistant handlers; Start and Remove through the
// page's own. Rows are kept by key and updated in place, so a reread keeps a
// row's status sentence and focus, and passes run one at a time. Every
// app-supplied or recorded text is set as text, never as markup.
const appPageScript = `
const appData=el('app-page').dataset;
const appSubject={name:appData.name,title:appData.title,shown:appData.shown};
const appPath='/app/'+encodeURIComponent(appSubject.name);
const appPageSize=5;
if(typeof oaAppTile==='function'&&el('app-tile'))oaAppTile(appSubject.name,appSubject.title,el('app-tile'));
function appStatusLine(){const s=document.createElement('p');s.className='oa-status';s.setAttribute('role','status');s.setAttribute('aria-live','polite');s.setAttribute('data-state','idle');return s}
function appRowSay(row,state,sentence){if(!row||!row.status)return;row.status.textContent=sentence;row.status.setAttribute('data-state',state)}
function appWhen(ms){return ms?oaLocalTime(ms):''}
function appOutcomeWord(outcome){return outcome==='completed'?'Completed':capitalize(String(outcome||'').replace(/_/g,' '))}
// appRow is one oa-row: label, caption, controls and, when asked, its own
// status line. fill updates its texts in place.
function appRow(controls,withStatus){const row=document.createElement('div');row.className='oa-row';const text=document.createElement('div');text.className='oa-row-text';row.label=document.createElement('span');row.label.className='oa-row-label';row.caption=document.createElement('span');row.caption.className='oa-row-caption';text.append(row.label,row.caption);const control=document.createElement('div');control.className='oa-row-control';for(const c of controls||[])control.append(c);row.append(text,control);if(withStatus){row.status=appStatusLine();row.append(row.status)}return row}
function appFill(row,label,caption){if(row.label.textContent!==label)row.label.textContent=label;if(row.caption.textContent!==caption)row.caption.textContent=caption;row.caption.hidden=!caption}
// appList keeps one list's rows by key: new keys get a row, gone keys lose
// theirs, the rest are updated in place. An empty list shows one sentence.
function appList(listId,state,items,keyOf,make,fill,empty){
 const out=el(listId),next=new Map();
 const rows=items.map(item=>{const k=keyOf(item);let row=state.rows.get(k);if(!row)row=make(item);fill(row,item);next.set(k,row);return row});
 const same=state.drawn&&rows.length===state.order.length&&rows.every((row,i)=>state.order[i]===row);
 state.rows=next;state.order=rows;
 if(same)return;
 state.drawn=true;out.replaceChildren();
 if(!rows.length){const p=document.createElement('p');p.className='oa-empty';p.textContent=empty;out.append(p);return}
 for(const row of rows)out.append(row);
}
const appModelRows={rows:new Map(),order:[],drawn:false},appActivityRows={rows:new Map(),order:[],drawn:false},appRuleRows={rows:new Map(),order:[],drawn:false},appAnswerRows={rows:new Map(),order:[],drawn:false};
let appCalls=[],appAnswers=[],appRules=[],appDefaults=[],appRuleSubject=null,appScriptHost=false,appSharesCard=false,appRevision='',appPlain={},appRulesAvailable=false,appAssistant=null,appAssistantRevision='',appAnsweringRevoked=false,appActivityAll=false;
const appFailed={models:true,permissions:true};
// Models it uses: one row per model, most recently used first.
// appNeedsInference is true when this app used inference or holds a rule
// or default in the rights action family abstraction.inference/. Rules carry
// Action (policyRuleView), defaults carry action.
const appInferenceAction=a=>String(a||'').startsWith('abstraction.inference/');
function appNeedsInference(){return appCalls.length>0||appRules.some(r=>appInferenceAction(r&&r.Action))||appDefaults.some(d=>appInferenceAction(d&&d.action))}
// A failed read supplies no inference evidence. Apps already known to use
// inference keep their model group and its failure sentence.
function appShowModels(){const group=document.getElementById('app-models');if(group)group.hidden=!appNeedsInference()}
function renderAppModels(){
 appShowModels();
 const models=[],seen=new Set();for(const c of appCalls){const name=oaModelName(c.model);if(!seen.has(name)){seen.add(name);models.push(c)}}
 appList('app-models-list',appModelRows,models,c=>oaModelName(c.model),()=>appRow([],false),(row,c)=>appFill(row,oaModelName(c.model),'Last used '+appWhen(c.unixMs)+' on '+(c.server||'Model server')),'This app has not used a model yet.');
}
// Recent activity: model calls and the answers it gave, newest first, a
// page at a time.
let appMessages=[];
function appActivityItems(){const items=appMessages.map(m=>({key:'message:'+m.unixMs,ms:m.unixMs,label:m.label,caption:appWhen(m.unixMs)}));items.push(...appCalls.map(c=>({key:'call:'+c.unixMs+':'+c.model,ms:c.unixMs,label:'Used '+oaModelName(c.model),caption:appWhen(c.unixMs)+' · '+appOutcomeWord(c.outcome)})));for(const a of appAnswers){const ms=a.answered?Date.parse(a.answered):0;items.push({key:'answer:'+a.id,ms,label:String(a.sentence||'').replace(/[.]$/,''),caption:(a.kind==='choice'?'Chose '+(a.optionLabel||a.option)+' for you':a.option==='allow'?'Allowed for you':'Not now for you')+(ms?' · '+appWhen(ms):'')})}return items.sort((a,b)=>b.ms-a.ms)}
function renderAppActivity(){const items=appActivityItems();el('app-activity').hidden=!items.length;appList('app-activity-list',appActivityRows,items.slice(0,1),i=>i.key,()=>{const a=document.createElement('a');a.className='app-activity-all';a.href=el('app-activity-list').dataset.all||'';a.textContent='See all in Activity ›';return appRow([a],false)},(row,i)=>appFill(row,i.label,i.caption),'')}
// Permissions: what this app may do today. Its own rules, each with a switch
// (off blocks it) and Remove; then each default for all apps that applies to
// it (rights RIGHTS-R22), with Block, which saves this app's own block, and a
// link to the default's switch. A script host receives no default; one row
// says so.
const appRightsText={forbidden:'OpenAbstractions did not permit this Panel to change permissions; nothing was changed.',conflict:'Permissions changed meanwhile; nothing was changed. Try again.',unavailable:'The permission service is unavailable; nothing was changed.',invalid:'This permission is changed on Permissions.'};
function appRulePhrase(r){const phrase=appPlain[r.Action];return oaRuleWords(phrase?capitalize(phrase):oaActionFallback(r.Action),r).label}
function appRuleKey(r){return 'rule:'+JSON.stringify([r.Subject.Account,r.Action,r.Resource])}
// appRuleCaption is a permission's second line when it says something: its
// place, such as Hugging Face, and how long it lasts. Words that name no
// place, such as Account, are left out.
const appQuietWords=new Set(['account','any','all','everything','*']);
// appRuleWhere is the one wording of a permission's place for both the
// switch rows and the plain list: "On Hugging Face" as a second line, and
// "Look up models on Hugging Face" in a sentence. How long it lasts stays
// in the second line.
// A site is a named web host such as Hugging Face, or a web address; other
// targets, such as stored content, keep their own words.
function appRuleSite(r){const x=String(r&&r.Resource||'');return !r.Label&&(/^site:/.test(x)||/^[a-z0-9-]+(\.[a-z0-9-]+)+$/.test(x)||(typeof oaResourceTitles==='object'&&Object.prototype.hasOwnProperty.call(oaResourceTitles,x)))}
function appRuleWhere(r){const when=oaRuleWhen(r);const place=oaRuleWords('',r).caption.split(' · ').filter(p=>p&&p!==when&&!appQuietWords.has(p.trim().toLowerCase())).join(', ');return {place,when,site:!!place&&appRuleSite(r)}}
function appRuleCaption(r){const w=appRuleWhere(r);return [w.site?'On '+w.place:w.place,w.when].filter(Boolean).join(' · ')}
function appRuleSentence(r){const w=appRuleWhere(r);return appRulePhrase(r)+(w.site?' on '+w.place:w.place?' · '+w.place:'')}
// Each permission has one switch, named by the permission. Its Allow lasts
// until removed; its Block keeps a timed rule's remaining time. Remove is on
// the Permissions page.
function appPermissionRow(){
 const toggle=document.createElement('input');toggle.type='checkbox';toggle.className='switch';
 const row=appRow([toggle],true);row.toggle=toggle;
 toggle.onchange=()=>{const r=row.rule,permit=!!toggle.checked,edit={edit:'set',permit};if(!permit&&r.Expires&&!r.Expired){const left=Date.parse(r.Expires)-Date.now();if(left>0)edit.ttl_ms=Math.max(1000,Math.round(left))}return appRuleEdit(r,edit,row,appRulePhrase(r)+(permit?' is allowed.':' is blocked.'))};
 return row;
}
function appFillPermission(row,r){row.rule=r;appFill(row,appRulePhrase(r),appRuleCaption(r));row.toggle.checked=!!r.Permit&&!r.Stale;row.toggle.setAttribute('aria-label',appRulePhrase(r))}
// A default row has the same one switch: turning it off saves this app's
// own block, which then shows as the app's own permission.
function appDefaultRow(){
 const toggle=document.createElement('input'),all=document.createElement('a');toggle.type='checkbox';toggle.className='switch';all.textContent='Change for all apps';all.href=appData.defaults||'';
 const row=appRow([toggle,all],true);row.toggle=toggle;
 toggle.onchange=()=>{const d=row.d;if(toggle.checked)return;if(!appRuleSubject){toggle.checked=true;appRowSay(row,'error','This app cannot be blocked here; nothing was changed.');return}
  return appRuleEdit({Subject:appRuleSubject,Action:d.action,Resource:d.resource},{edit:'set',permit:false},row,d.label+' is blocked for '+appSubject.title+'.')};
 return row;
}
function appFillDefault(row,d){row.d=d;appFill(row,d.label,'Allowed for all apps');row.toggle.checked=true;row.toggle.setAttribute('aria-label','Allow '+d.label+' for '+appSubject.title)}
function appPermissionItems(){const items=appSharesCard?[{kind:'note',key:'note:card'}]:[];items.push(...appRules.map(r=>({kind:'rule',key:appRuleKey(r),rule:r})));for(const d of appDefaults)items.push({kind:'default',key:'default:'+d.name,d});if(appScriptHost)items.push({kind:'note',key:'note:script-host'});return items}
// appOff is '' while the app is on, 'off' while the person turned it off
// and 'not_on' before it is turned on. Then the permissions show as a plain
// list: its own permissions and those it asks for.
let appOff='',appNotAllowedRows=[];
function appSetOff(mode){if(mode===appOff)return;appOff=mode;el('app-permissions-heading').textContent=mode==='not_on'?'Permissions needed by this app':'Permissions used by this app';renderAppPermissions();renderAppNotAllowed(appNotAllowedRows)}
function appPermissionsPlain(){const seen=new Set(),items=[];const add=(label,caption)=>{const t=caption?label+' · '+caption:label;if(label&&!seen.has(t)){seen.add(t);items.push(t)}};
 for(const r of appRules)if(r.Permit&&!r.Stale)add(appRuleSentence(r),'');for(const n of appNotAllowedRows)add(n.label,n.caption);return items}
function renderAppPermissions(){
 const plain=el('app-permissions-plain'),list=el('app-permissions-list');plain.hidden=!appOff;list.hidden=!!appOff;el('app-permissions-all').hidden=!!appOff;
 if(appOff){const items=appPermissionsPlain();if(!items.length)items.push('This app has no permissions.');plain.replaceChildren();plain.append(...items.map(t=>{const li=document.createElement('li');li.textContent=t;return li}));return}
 appList('app-permissions-list',appRuleRows,appPermissionItems(),i=>i.key,
 i=>i.kind==='rule'?appPermissionRow():i.kind==='default'?appDefaultRow():appRow([],false),
 (row,i)=>i.kind==='rule'?appFillPermission(row,i.rule):i.kind==='default'?appFillDefault(row,i.d):i.key==='note:card'?appFill(row,'Shares the graphics card with OpenAbstractions.',''):appFill(row,'Defaults for all apps','They never apply to this app: it runs scripts.'),
 'This app has no permissions.')}
async function appRuleEdit(r,edit,row,sentence){
 if(!appRulesAvailable){appRowSay(row,'error','The permission list is unavailable; nothing was changed.');return}
 appRowSay(row,'loading','Saving…');
 try{let x;for(const t of oaRuleTargets(r)){x=await call('/rights',{...edit,revision:appRevision,account:t.Subject.Account,program:t.Subject.Program,action:t.Action,resource:t.Resource});if(x.Outcome!=='applied')break;appRevision=x.Revision||appRevision}
  await appFacts();
  const now=appRuleRows.rows.get(appRuleKey(r)),line=x.Outcome==='applied'?sentence:appRightsText[x.Outcome]||'The permission was not changed.',state=x.Outcome==='applied'?'ok':'error';
  if(now)appRowSay(now,state,line);else oaSetStatus('app-permissions-status',state,line);
 }catch(e){appRowSay(row,'error',oaPlain(e&&e.message||e).line)}}
// Urgent messages: the pairs whose receiver is this app. The group stays
// hidden for an app that is no agent and while the switches do not read.
let appInterruptRevision='';const appInterruptRows={rows:new Map(),order:[]};
async function appInterruptRead(){
 try{const v=await call('/rights/message-interrupt',undefined,appRun&&appRun.signal);const pairs=v.outcome==='page'?(v.pairs||[]).filter(p=>p.receiverApp===appData.name):[];
  appInterruptRevision=v.revision||'';el('app-interrupt').hidden=!pairs.length;
  appList('app-interrupt-list',appInterruptRows,pairs,p=>p.senderApp,appInterruptRow,(row,p)=>{row.pair=p;appFill(row,p.label,p.caption);row.toggle.checked=!!p.on;row.toggle.setAttribute('aria-label',p.label)},'')
 }catch{el('app-interrupt').hidden=true}}
function appInterruptRow(){
 const toggle=document.createElement('input');toggle.type='checkbox';toggle.className='switch';
 const row=appRow([toggle],true);row.toggle=toggle;
 toggle.onchange=async()=>{const p=row.pair,on=!!toggle.checked;toggle.disabled=true;appRowSay(row,'loading','Saving…');
  try{const r=await call('/rights/message-interrupt',{revision:appInterruptRevision,sender:p.senderApp,receiver:p.receiverApp,on});
   if(r.outcome==='applied'){appInterruptRevision=r.revision||appInterruptRevision;appRowSay(row,'ok',r.message||'')}else{toggle.checked=!on;appRowSay(row,'error',r.message||appRightsText[r.outcome]||'The permission was not changed.')}
  }catch(e){toggle.checked=!on;appRowSay(row,'error',oaPlain(e&&e.message||e).line)}finally{toggle.disabled=false;await appInterruptRead()}};
 return row;
}
// Answering for you: shown while this app answers for the person, and after
// a revoke here so its sentence stays readable.
function renderAppAnswering(){
 el('app-answering').hidden=!(appAssistant||appAnsweringRevoked);
 el('app-answering-revoke').disabled=!appAssistant;
 appList('app-answered-list',appAnswerRows,appAnswers.slice(0,appPageSize),a=>a.id,()=>appRow([],false),(row,a)=>appFill(row,String(a.sentence||'').replace(/\.$/,''),(a.kind==='choice'?'Chose '+(a.optionLabel||a.option):a.option==='allow'?'Allowed':'Not now')+(a.answered?' · '+appWhen(Date.parse(a.answered)):'')),'It has not answered a question yet.');
}
el('app-answering-revoke').onclick=async()=>{if(!appAssistant){oaSetStatus('app-answering-status','idle','This app does not answer for you.');return}
 try{const r=await call('/rights/assistant',{action:'stop',program:appAssistant.program,revision:appAssistantRevision,alsoRevokeGrants:false});if(r.outcome==='applied')appAnsweringRevoked=true;oaSetStatus('app-answering-status',r.outcome==='applied'?'ok':'error',r.message);await appFacts()}catch(e){oaShowError('app-answering-status',e)}};
// One facts pass at a time. A part's status line is written when its read
// fails and cleared only when it recovers.
let appFactsChain=Promise.resolve();
let appPermissionsGeneration=0;
function appFacts(){const run=appFactsChain.then(appFactsPass);appFactsChain=run.catch(()=>{});return run}
function appPartFailed(part,id,sentence){appFailed[part]=true;oaSetStatus(id,'error',sentence)}
function appPartRecovered(part,ids){if(!appFailed[part])return;appFailed[part]=false;for(const id of ids)oaSetStatus(id,'idle','')}
function invalidateAppPermissions(){appPermissionsGeneration++;appRulesAvailable=false;appRevision='';appRules=[];appDefaults=[];appPlain={};appRuleSubject=null;appScriptHost=false;appSharesCard=false;appAssistant=null;appAssistantRevision='';appRuleRows.rows.clear();appRuleRows.order=[];appRuleRows.drawn=false;el('app-permissions-list').replaceChildren();appShowModels();renderAppAnswering()}
async function appFactsPass(){
 if(appRun&&appRun.signal.aborted)return;
 const readMark=appPermissionsGeneration;
 let f;
 try{f=await call(appPath+'/facts',undefined,appRun&&appRun.signal)}catch(e){if(appRun&&appRun.signal.aborted)return;invalidateAppPermissions();appFailed.models=appFailed.permissions=true;oaSetStatus('app-models-status','idle','');oaSetStatus('app-permissions-status','idle','Open All permissions to see them.');return}
 if((appRun&&appRun.signal.aborted)||readMark!==appPermissionsGeneration)return;
 if(f.outcome==='missing'){invalidateAppPermissions();appPartFailed('permissions','app-permissions-status','This app is no longer registered.');return}
 appShowRunning(f.running);
 appShowStarted(f.started);
 void appInterruptRead();
 if(f.rulesOutcome==='page'){appRevision=f.revision;appPlain=f.actionPlain||{};appRules=f.rules||[];appDefaults=f.defaults||[];appRuleSubject=f.subject||null;appScriptHost=!!f.scriptHost;appSharesCard=!!f.sharesCard;appRulesAvailable=true;appPartRecovered('permissions',['app-permissions-status']);renderAppPermissions()}
 else{invalidateAppPermissions();appFailed.permissions=true;oaSetStatus('app-permissions-status','idle','Open All permissions to see them.');el('app-permissions-caption').hidden=true}
 if(f.callsOutcome==='page'){appCalls=f.calls||[];appPartRecovered('models',['app-models-status'])}
 else{appPartFailed('models','app-models-status',f.callsOutcome==='forbidden'?'This Panel may not read model calls.':'Model calls are unavailable right now.')}
 appAssistant=appRulesAvailable?f.assistant||null:null;appAssistantRevision=appRulesAvailable?f.assistantRevision||'':'';
 if(appAssistant||appAnswers.length){try{const p=await call('/rights/answered?app='+encodeURIComponent(appSubject.name));if(p.outcome==='page')appAnswers=p.answers||[]}catch(e){}}
 appMessages=f.messages||[];
 renderAppModels();renderAppActivity();renderAppAnswering();renderAppNotAllowed(f.notAllowed||[]);
}
function renderAppNotAllowed(rows){appNotAllowedRows=rows;if(appOff){el('app-not-allowed').hidden=true;renderAppPermissions();return}el('app-not-allowed-list').replaceChildren(...rows.map(r=>{const d=document.createElement('div');d.className='oa-row';const t=document.createElement('div');t.className='oa-row-text';const l=document.createElement('span');l.className='oa-row-label';l.textContent=r.label;t.append(l);if(r.caption){const c=document.createElement('span');c.className='oa-row-caption';c.textContent=r.caption;t.append(c)}d.append(t);return d}));el('app-not-allowed').hidden=!rows.length}
// Saved permissions follow the rights observer; the facts are read again on
// a change and when the page becomes visible again. Nothing reads on a timer. A watch that
// fails or is unavailable keeps the list the facts read and watches again;
// only a refused watch hides the list.
function appPause(signal,ms){return new Promise(resolve=>{if(signal.aborted){resolve();return}const done=()=>{clearTimeout(timer);signal.removeEventListener('abort',done);resolve()},timer=setTimeout(done,ms);signal.addEventListener('abort',done,{once:true})})}
async function appFollowRights(run){let after='';while(!run.signal.aborted){try{if(!appRulesAvailable){await appPause(run.signal,5000);if(run.signal.aborted)return;await appFacts();continue}const o=await call('/rights/observe?'+new URLSearchParams({after}),undefined,run.signal);if(run.signal.aborted)return;if(o.Outcome==='changed'||o.Outcome==='unchanged'){after=o.Cursor;if(o.Outcome==='changed')await appFacts()}else if(o.Outcome==='forbidden'){invalidateAppPermissions();appPartFailed('permissions','app-permissions-status','This Panel may not read permissions.')}else await appPause(run.signal,5000)}catch(e){if(run.signal.aborted)return;await appPause(run.signal,5000)}}}
// Start and Remove act on the registry entry this page showed.
async function appAction(action,fields={}){return call(appPath+'/'+action,{confirm:true,shown:appSubject.shown,...fields})}
const appConnectButton=el('app-connect');
// A press that met a changed entry loads the page again with changed=1, and
// the loaded page says why beside its current requests.
if(appConnectButton)appConnectButton.onclick=async()=>{
 appConnectButton.disabled=true;
 oaSetStatus('app-connect-status','loading','Connecting '+appSubject.title+'…');
 try{
  const r=await appAction('connect',{revision:appConnectButton.dataset.revision});
  const saved=r.outcome==='applied'||r.outcome==='unchanged';
  oaSetStatus('app-connect-status',saved?'ok':'error',r.message);
  if(r.outcome==='unsupported')appConnectButton.hidden=true;
  else if(r.outcome==='conflict'){const q=new URLSearchParams(location.search);q.set('changed','1');location.search='?'+q;return}
  else if(saved)await appFacts();
 }catch(e){oaShowError('app-connect-status',e)}
 appConnectButton.disabled=false;
};
if(appConnectButton)appConnectButton.disabled=false;
if(appConnectButton&&new URLSearchParams(location.search).get('changed')==='1'){oaSetStatus('app-connect-status','error','The app changed. Review its current requests.');try{const q=new URLSearchParams(location.search);q.delete('changed');if(typeof history!=='undefined'&&history.replaceState)history.replaceState(null,'',location.pathname+'?'+q)}catch(e){}}
// Open starts the app through the runtime's owned launch; once it runs the
// button reads Running.
const appOpen=el('app-open');
// appOpenNext shows the link to the page that holds a failed Open's next
// step: the app's own page with its declared setup section.
function appOpenNext(path){const line=el('app-open-next-line'),link=el('app-open-next');if(!line||!link)return;const ok=/^\/app\/[^\/?#]+$/.test(path||'');line.hidden=!ok;if(ok)link.href=path+'?k='+encodeURIComponent(key||'')}
let appOpening=false,appRemoved=false;
// The head's button follows the app on every facts read: Running while it
// runs, whoever opened it, and Open again once it stops.
function appShowRunning(running){if(!appOpen||typeof running!=='boolean'||appOpening||appRemoved)return;appOpen.textContent=running?'Running':'Open';appOpen.disabled=running;appOpen.className=running?'':'oa-primary'}
if(appOpen)appOpen.onclick=async()=>{appOpening=true;appOpen.disabled=true;oaSetStatus('app-open-status','loading','Opening '+appSubject.title+'…');let running=false;try{const r=await appAction('start');running=r.outcome==='ready';oaSetStatus('app-open-status',running||r.outcome==='not_ready'?'ok':'error',r.message);appOpenNext(r.next)}catch(e){oaShowError('app-open-status',e)}appOpening=false;if(running){appOpen.textContent='Running';appOpen.className=''}else appOpen.disabled=false};
// A server OpenAbstractions started shows its line while it runs, with Stop
// when the app declares a starter-only stop.
const appStartedGroup=el('app-started'),appStartedLine=el('app-started-line'),appStartedStop=el('app-started-stop');
let appStopping=false,appStartedOccurrence='';
function appShowStarted(started){
 const occurrence=started&&typeof started.occurrence==='string'?started.occurrence:'';
 if(occurrence!==appStartedOccurrence)appStopping=false;
 appStartedOccurrence=occurrence;if(!appStartedGroup)return;
 appStartedGroup.hidden=!occurrence;
 if(occurrence&&appStartedLine&&appStartedLine.textContent!==started.line)appStartedLine.textContent=started.line;
 if(appStartedStop){appStartedStop.hidden=!(occurrence&&started.stop===true);appStartedStop.disabled=appStopping||!occurrence}
}
if(appStartedStop)appStartedStop.onclick=async()=>{
 const occurrence=appStartedOccurrence;if(!occurrence)return;
 appStopping=true;appStartedStop.disabled=true;
 try{
  const r=await appAction('stop',{start_occurrence:occurrence});
  if(occurrence!==appStartedOccurrence)return;
  oaSetStatus('app-started-status',r.outcome==='applied'?'ok':'error',r.message);
  if(r.outcome!=='applied'){appStopping=false;appStartedStop.disabled=false}
 }catch(e){if(occurrence===appStartedOccurrence){appStopping=false;appStartedStop.disabled=false;oaShowError('app-started-status',e)}}
};
// Open on Setup and in the Apps list arrives here with open=1: that press
// was the person's, so the page opens the app once and drops the flag.
var appOpenedOnArrival=Promise.resolve();
if(appOpen&&new URLSearchParams(location.search).get('open')==='1'){try{const q=new URLSearchParams(location.search);q.delete('open');if(typeof history!=='undefined'&&history.replaceState)history.replaceState(null,'',location.pathname+'?'+q)}catch(e){}if(!appOpen.disabled)appOpenedOnArrival=appOpen.onclick()}
// A step that changed nothing reads as an error with its own sentence.
const appDone=r=>r&&(r.outcome==='applied'||r.outcome==='unknown');
let appRemoveArmed=false;
el('app-remove').onclick=async()=>{const button=el('app-remove');
 if(!appRemoveArmed){appRemoveArmed=true;button.textContent='Remove '+appSubject.title;oaSetStatus('app-remove-status','idle','Select Remove '+appSubject.title+' again to remove it.');return}
 button.disabled=true;oaSetStatus('app-remove-status','loading','Removing '+appSubject.title+'…');
 try{const r=await appAction('remove');if(!appDone(r)){appRemoveArmed=false;button.disabled=false;button.textContent='Remove…';oaSetStatus('app-remove-status','error',r.message);return}oaSetStatus('app-remove-status','ok',r.message);appRemoved=true;if(appOpen)appOpen.disabled=true}catch(e){appRemoveArmed=false;button.disabled=false;button.textContent='Remove…';oaShowError('app-remove-status',e)}};
var appFactsReady=appFacts();
if(typeof oaOnRuntimeBack==='function')oaOnRuntimeBack(appFacts);
// The screenshot tool waits for data-ready once the first reads finished.
var appArrived=appFactsReady.then(()=>{if(typeof oaReady==='function')oaReady()});
const appRun=typeof AbortController==='undefined'?null:new AbortController();
var appWatchReady=appRun?appFactsReady.then(()=>appFollowRights(appRun)):Promise.resolve();
if(typeof window!=='undefined'&&typeof window.addEventListener==='function')window.addEventListener('pagehide',()=>{if(appRun)appRun.abort();invalidateAppPermissions()});
if(typeof document.addEventListener==='function'){document.addEventListener('visibilitychange',()=>{if((!appRun||!appRun.signal.aborted)&&document.visibilityState!=='hidden')appFacts()})}
`

type appActionBody struct {
	Confirm         bool   `json:"confirm"`
	Shown           string `json:"shown"`
	Revision        string `json:"revision,omitempty"`
	StartOccurrence string `json:"start_occurrence,omitempty"`
	// Boxed is the person's choice on the "Run in its box" switch (app_box.go).
	Boxed *bool `json:"boxed,omitempty"`
}

type appActionReply struct {
	Outcome string `json:"outcome"`
	Message string `json:"message"`
	// Next is the Panel page that holds the next step Message names,
	// when another page holds it.
	Next string `json:"next,omitempty"`
	// Later says the app comes back at its next start, as Message tells.
	Later bool `json:"later,omitempty"`
}

func decodeAppAction(w http.ResponseWriter, r *http.Request) (appActionBody, bool) {
	var body appActionBody
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return body, false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	decoder.DisallowUnknownFields()
	var extra any
	if decoder.Decode(&body) != nil || decoder.Decode(&extra) != io.EOF || !body.Confirm {
		http.Error(w, "one confirmed request is required", http.StatusBadRequest)
		return body, false
	}
	return body, true
}

// appStart starts a registered app through the registry's own activation
// recipe after the person's click. The runtime owns the launch and its
// permission; the Panel adds nothing to the recipe.
func (p *servicePanel) appStart(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppAction(w, r)
	if !ok {
		return
	}
	read, cancelRead := context.WithTimeout(r.Context(), appOpenBudget)
	defer cancelRead()
	apps, entry, _, err := p.appPageApplications(read, name)
	if err != nil {
		panelError(w, err)
		return
	}
	if entry == nil || applicationDigest(&entry.Descriptor) != body.Shown {
		http.Error(w, "the registered entry changed since this page was shown; reload and review it again", http.StatusConflict)
		return
	}
	title := appEntryTitle(*entry)
	ctx, cancel := panelCall(r)
	defer cancel()
	p.logAction(ctx, "application.activate", map[string]string{"application.name": name})
	result, err := apps.Activate(ctx, name)
	if err != nil {
		panelError(w, err)
		return
	}
	reply := appActionReply{Outcome: result.Outcome.String(), Message: appOpenSentence(title, result)}
	if result.Outcome == fwire.ApplicationActivationOutcomeIdentityRefused {
		reply.Message, reply.Next = appStartFailure(title, name, entry.Descriptor.Program, appDeclaresSetup(ctx, name))
	}
	panelJSON(w, reply)
}

// appDeclaresSetup reports whether name's kept Panel manifest declares a
// section marked setup. An unreadable manifest writes one log line
// (appSectionsOpen) and reads as none.
func appDeclaresSetup(ctx context.Context, name string) bool {
	s := appSectionsOpen(ctx, name)
	if s == nil {
		return false
	}
	for i, sec := range s.manifest.Panel.Sections {
		if i >= appSectionsMax {
			break
		}
		if sec.Setup {
			return true
		}
	}
	return false
}

// appStartFailure is the sentence and next step for an Open whose program
// the runtime could not start (identity_refused). The runtime's reason is
// one code; the Panel names what it can see itself: whether the program is
// still on this PC. The next step is the app's page when the app
// declares a setup section (ruling 2026-11-28 1.4).
func appStartFailure(title, name, program string, setup bool) (string, string) {
	missing := false
	if program != "" {
		_, err := os.Stat(program)
		missing = errors.Is(err, os.ErrNotExist)
	}
	next := ""
	if setup {
		next = "/app/" + url.PathEscape(name)
	}
	if missing {
		return title + "'s program is no longer on this PC. Reinstall " + title + ", then select Open again.", next
	}
	return title + "'s program did not start. Reinstall " + title + ", then select Open again.", next
}

// appOpenBudget bounds the directory read before an Open. The Open itself
// runs on the click's context until the runtime answers.
var appOpenBudget = 40*time.Second + 30*time.Second + 5*time.Second

// appOpenSentence is the app page's one sentence for an Open's outcome.
func appOpenSentence(title string, result fwire.ApplicationActivationResult) string {
	switch result.Outcome {
	case fwire.ApplicationActivationOutcomeReady:
		return title + " is open."
	case fwire.ApplicationActivationOutcomeNotReady:
		if result.Reason == "consent" {
			return "OpenAbstractions is waiting for your answer to open " + title + ". Answer its question, then select Open again."
		}
		return title + " is opening."
	case fwire.ApplicationActivationOutcomeDisabled:
		return "Open " + title + " from its own shortcut."
	case fwire.ApplicationActivationOutcomeForbidden:
		if result.Reason == "consent" {
			return "You answered Not now. " + title + " stays closed."
		}
		return "OpenAbstractions did not let the Panel open " + title + "."
	case fwire.ApplicationActivationOutcomeIdentityRefused:
		return "OpenAbstractions could not start " + title + "'s program."
	}
	return title + " did not open."
}

// appRemoveFailure is the log record of a Remove the service refused: its
// outcome, its reason and the Applications contract the Panel used, "native"
// for applications@3 or "legacy" for the @2 listing it falls back to. It is
// nil for an applied Remove and for an entry already gone.
func appRemoveFailure(apps setupApplications, name string, change fwire.ApplicationChange) map[string]string {
	if change.Outcome == fwire.ApplicationOutcomeApplied || change.Outcome == fwire.ApplicationOutcomeUnknown {
		return nil
	}
	client := "legacy"
	if isNativeApplications(apps) {
		client = "native"
	}
	return map[string]string{"application.name": name, "application.outcome": change.Outcome.String(),
		"application.reason": change.Reason, "application.client": client}
}

// appRemove removes a registered app's entry after the person's second
// click. Removing the entry changes no file and grants nothing.
func (p *servicePanel) appRemove(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppAction(w, r)
	if !ok {
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	apps, entry, _, err := p.appPageApplications(ctx, name)
	if err != nil {
		panelError(w, err)
		return
	}
	if entry == nil || applicationDigest(&entry.Descriptor) != body.Shown {
		http.Error(w, "the registered entry changed since this page was shown; reload and review it again", http.StatusConflict)
		return
	}
	p.logAction(ctx, "application.remove", map[string]string{"application.name": name})
	change, err := appRemoveForPerson(ctx, apps, name, body.Shown)
	if errors.Is(err, errAppEntryChanged) {
		http.Error(w, "the registered entry changed since this page was shown; reload and review it again", http.StatusConflict)
		return
	}
	if err != nil {
		p.logAction(ctx, "application.remove.failed", map[string]string{"application.name": name, "application.error": err.Error()})
		panelError(w, err)
		return
	}
	if failure := appRemoveFailure(apps, name, change); failure != nil {
		p.logAction(ctx, "application.remove.failed", failure)
	}
	title := appEntryTitle(*entry)
	switch change.Outcome {
	case fwire.ApplicationOutcomeApplied:
		message := "Removed " + title + " from OpenAbstractions."
		panelJSON(w, appActionReply{Outcome: "applied", Message: message})
	case fwire.ApplicationOutcomeUnknown:
		panelJSON(w, appActionReply{Outcome: "unknown", Message: title + " was already removed."})
	default:
		panelJSON(w, appActionReply{Outcome: change.Outcome.String(), Message: title + " was not removed. Try again."})
	}
}

// personRemover is an applications client that records the person's Remove,
// which keeps the app out until the person connects it again.
type personRemover interface {
	RemoveForPerson(ctx context.Context, name string) (fwire.ApplicationChange, error)
}

// errAppEntryChanged is a Remove that found a registration other than the one
// the person was shown.
var errAppEntryChanged = errors.New("the registered entry changed since the page was shown")

// appRemoveForPerson removes name as the person. A directory entry without
// a native registration is removed with Remove. An app that registers
// again between the read and the Remove answers conflict; the Remove then
// reads the registration again and removes it while it is still the one the
// person was shown, until the caller's time ends. A different registration
// returns errAppEntryChanged.
func appRemoveForPerson(ctx context.Context, apps setupApplications, name, shown string) (fwire.ApplicationChange, error) {
	for {
		var change fwire.ApplicationChange
		var err error
		if person, ok := apps.(personRemover); ok {
			change, err = person.RemoveForPerson(ctx, name)
		} else {
			change, err = apps.Remove(ctx, name)
		}
		if err != nil || change.Outcome != fwire.ApplicationOutcomeConflict || ctx.Err() != nil {
			return change, err
		}
		page, err := apps.Observe(ctx, "", 0)
		if err != nil {
			return change, nil
		}
		if entry := appPageListed(page, name); entry != nil && applicationDigest(&entry.Descriptor) != shown {
			return change, errAppEntryChanged
		}
	}
}

// appStateScript draws the app's state from /apps/rows: the switch in the
// head and the box above the permissions. The switch's Off removes the app
// for this person (RemoveForPerson) and its On connects it. The box shows
// only when the app does not work as it is: turned off, not turned on yet, a
// restart, a fault. appOff tells the permissions to show as a plain list.
const appStateScript = `
function appAbout(r){const parts=[r.integration_version?'Version '+r.integration_version:'',r.installed?'Installed '+r.installed:'',r.app_version?appSubject.title+' '+r.app_version:''].filter(Boolean);
 const line=parts.join(' · ');el('app-about-integration').textContent=line;el('app-about-integration-row').hidden=!line;const shown=!!line;
 const u=el('app-about-uninstall');if(u)u.hidden=!r.integration_version;
 if(shown)el('app-about').hidden=false}
// appStateWords is the box for one row: its line, its second line, and the
// button it offers. A working app gets no box.
// A page without the permissions list (data-permissions="none") names
// none below.
function appStateWords(r){const t=appSubject.title,box=el('app-state'),listed=!(box&&box.dataset&&box.dataset.permissions==='none');
 if(r.act==='turn_on'&&/ was changed · Waiting for your answer$/.test(r.line))return {mode:'off',line:t+' was changed',caption:'The new version waits for your answer. Turn it on to allow it and keep its permissions.'};
 if(r.act==='turn_on'&&/^Not turned on/.test(r.line))return {mode:'not_on',line:t+' is not turned on yet',caption:listed?'Turn it on to give it the permissions below.':'Turn it on to give it its permissions.'};
 if(r.act==='turn_on'&&!r.running)return {mode:'off',line:t+' is turned off here',caption:listed?'Turn it on to give it the permissions below.':'Turn it on to give it its permissions.'};
 if(r.act==='turn_on')return {mode:'off',line:t+' is turned off here',caption:listed?'It still runs, without the permissions below. Turn it on to give them back.':'It still runs, without its permissions. Turn it on to give them back.'};
 if(r.act==='retry'&&r.tone==='bad')return {mode:'on',line:"Couldn't connect "+t,caption:r.line,button:'Try again'};
 if(r.act==='retry')return {mode:'on',line:r.line,button:r.button||'Try again'};
 if(r.act==='get')return {mode:'missing',line:r.line,button:r.button,href:r.href};
 if(r.tone==='warn'||/^Connecting/.test(r.line))return {mode:'on',line:/^Connecting/.test(r.line)?'Connecting…':r.line};
 return {mode:'on'}}
// While the row carries asking, the person has a question from
// OpenAbstractions to answer: the page shows its sentence and asks for the
// rows once more, which the Panel answers when the question is over.
let appStateBusy=false,appStateAsked=false;
// While the row says Connecting, one request waits for its end in the same way.
let appStateConnecting=false;
// A failed read, or one without this app's row, asks once more for the
// moment the runtime's states hold the app; the page keeps the row it last
// drew meanwhile.
let appStateWaiting=false,appStateLast=null;
// appTurnOn connects the app and says why when it did not. An app that
// comes back at its next start has no row until then; its message stays. The
// page's Connect button carries the registration the page showed.
async function appTurnOn(){const shown=el('app-connect'),x=await appAction('connect',shown&&shown.dataset&&shown.dataset.revision?{revision:shown.dataset.revision}:{});if(!appDone(x)&&x.outcome!=='unchanged'){oaSetStatus('app-state-status','error',x.message);return}
 oaSetStatus('app-state-status','idle',x.outcome==='applied'&&x.later?x.message:'')}
function appStateSwitch(on,act){const s=el('app-switch'),w=el('app-switch-wrap');if(!s||!w)return;w.hidden=false;s.checked=on;s.disabled=appStateBusy;
 s.onchange=async()=>{const turnOn=!!s.checked;appStateBusy=true;s.disabled=true;oaSetStatus('app-state-status','loading',turnOn?'Turning on '+appSubject.title+'…':'Turning off '+appSubject.title+'…');
  try{if(turnOn)await appTurnOn();else{const x=await appAction('remove');if(!appDone(x)){appStateBusy=false;s.checked=true;s.disabled=false;oaSetStatus('app-state-status','error',x.message);return}if(!appStateAsked)oaSetStatus('app-state-status','idle','')}}
  catch(e){oaShowError('app-state-status',e)}appStateBusy=false;appStateRead()}}
async function appStateRead(after){const answered=after==='answered',settled=after==='settled',shows=after==='shows';if(shows)appStateWaiting=true;let v;try{v=await call('/apps/rows'+(after?'?'+after+'='+encodeURIComponent(appSubject.name):''))}catch(e){if(settled)appStateConnecting=false;if(answered){appStateAsked=false;oaSetStatus('app-state-status','idle','')}
  if(shows){appStateWaiting=false;if(!appStateLast)oaShowError('app-state-status',e);return}
  if(!appStateWaiting)appStateRead('shows');return}
 if(settled)appStateConnecting=false;if(shows)appStateWaiting=false;
 const r=v.served&&(v.yours||[]).find(x=>x.application===appSubject.name);if(!r){if(v.served&&!appStateWaiting&&!shows)appStateRead('shows');return}
 appStateLast=r;
 if(r.asking){oaSetStatus('app-state-status','idle',r.asking);if(answered||!appStateAsked){appStateAsked=true;appStateRead('answered')}}
 else if(appStateAsked){appStateAsked=false;oaSetStatus('app-state-status','idle','')}
 if(/^Connecting/.test(r.line)&&!settled&&!appStateConnecting){appStateConnecting=true;appStateRead('settled')}
 appAbout(r);for(const id of ['app-remove-section','app-connect-section']){const g=el(id);if(g)g.hidden=true}
 const w=appStateWords(r),notice=el('app-state').dataset&&el('app-state').dataset.notice;
 if(typeof appStateReload==='function'&&w.mode==='on'&&!r.asking){appStateReload();return}
 appStateSwitch(w.mode==='on'||w.mode==='missing',r.act);
 const line=w.line||notice||'';el('app-state').hidden=!line;el('app-state-line').textContent=line;
 const cap=el('app-state-caption');cap.textContent=w.caption||'';cap.hidden=!w.caption;
 const b=el('app-state-button');b.hidden=!w.button;b.textContent=w.button||'';
 b.onclick=async()=>{b.disabled=true;
  try{if(w.href){window.open(w.href,'_blank','noopener')}else if(w.button){oaSetStatus('app-state-status','loading','Connecting');await appTurnOn()}}
  catch(e){oaShowError('app-state-status',e)}b.disabled=false;appStateRead()};
 appSetOff(w.mode==='off'||w.mode==='not_on'?w.mode:'')}
appStateRead();
`
