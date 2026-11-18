package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// appConnectButtonHTML opens the Connect button up to its revision. The page
// arrives with the button disabled and its script enables it, so every press
// the page accepts has a handler.
const appConnectButtonHTML = `<button id="app-connect" class="oa-primary" disabled data-revision="`

func appConnectGroup(n *nativeApplications, names *programTitler) string {
	if n.manifest == nil || n.revision == "" || n.disabled {
		return ""
	}
	title := shownAppTitle(n.manifest.Name, n.manifest.Title, "")
	if title == "" {
		title = n.manifest.Name
	}
	var rows, technical []string
	for _, request := range n.manifest.Requests {
		var resource string
		if json.Unmarshal([]byte(request.Resource), &resource) != nil {
			// Requests that narrow the app's own commands confer no right.
			if target, err := grants.DecodeAppCommandTarget([]byte(request.Resource)); err == nil {
				resource = target.Command + " in " + target.App
			} else {
				continue
			}
		}
		technical = append(technical, request.Action+" "+resource)
		caption := ""
		if request.Action != "abstraction.asks/question.ask" && request.Action != grants.NotificationPostAction &&
			(strings.HasPrefix(request.Action, "abstraction.asks/") || strings.HasPrefix(request.Action, "abstraction.rights/")) {
			caption = "Asks you when " + title + " first uses this."
		} else if words, _ := ruleRowWords(names, policyRuleView{Action: request.Action, Resource: resource}); !strings.EqualFold(strings.TrimSuffix(words, "."), strings.TrimSuffix(strings.TrimSpace(request.Purpose), ".")) {
			caption = words
		}
		rows = append(rows, oaRow(strings.TrimSuffix(strings.TrimSpace(request.Purpose), "."), caption, "", ""))
	}
	if len(rows) == 0 {
		return ""
	}
	caption := "Review the permissions " + title + " is asking for."
	if n.scriptHost {
		caption = title + " runs scripts. What you allow here covers any script it runs."
	}
	rows = append(rows, oaRow("Allow these requests", "",
		appConnectButtonHTML+html.EscapeString(n.revision)+`">Connect</button>`, "app-connect-status"))
	rows = append(rows, oaTechnicalDetails("<pre>"+html.EscapeString(strings.Join(technical, "\n"))+"</pre>"))
	return oaGroup("app-connect-section", title+" asks for permissions", caption, rows...)
}

func (p *servicePanel) appConnect(w http.ResponseWriter, r *http.Request, name string) {
	body, ok := decodeAppAction(w, r)
	if !ok {
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	p.logAction(ctx, "application.connect", map[string]string{"application.name": name})
	party, agent := appConnectAgent(name)
	if body.Revision == "" && p.appTurnOnRemoved(w, ctx, name, agent) {
		return
	}
	if agent && body.Revision == "" {
		p.appTurnOnAgent(w, ctx, name, party)
		return
	}
	// Connect acts on the native entry the page showed. A read that fails is
	// unavailable; only an entry that is gone or changed is a conflict.
	apps, err := appPageNative(p, ctx, name)
	var entry *fwire.ApplicationEntry
	if err == nil {
		entry, err = appPageObserve(ctx, apps, name)
	}
	if err != nil {
		slog.Warn("app page: could not connect", "app", name, "cause", panelErrorCause(err), "error", err.Error(), "step", "read entry")
		p.appConnectStopped(name, "")
		panelError(w, err)
		return
	}
	native, _ := apps.(*nativeApplications)
	if changed := appConnectChange(native, entry, body); changed != "" {
		slog.Warn("app page: could not connect", "app", name, "cause", "conflict", "reason", changed)
		panelJSON(w, appActionReply{Outcome: "conflict", Message: "The app changed. Review its current requests."})
		return
	}
	result, err := native.connect(ctx, body.Revision)
	if err == nil && result.Outcome != applications.ConnectOutcomeApplied && result.Outcome != applications.ConnectOutcomeUnchanged {
		slog.Warn("app page: could not connect", "app", name, "cause", result.Outcome.String(), "reason", result.Reason)
	}
	title := appEntryTitle(*entry)
	if appUnknownMethod(err) {
		slog.Warn("Connect answered unknown_method for {app}", "component", "app page", "app", name)
		p.appConnectStopped(name, title)
		panelJSON(w, appActionReply{Outcome: "unsupported", Message: "Restart OpenAbstractions to finish the update, then connect."})
		return
	}
	if err != nil {
		slog.Warn("app page: could not connect", "app", name, "cause", panelErrorCause(err), "error", err.Error())
		p.appConnectStopped(name, title)
		panelError(w, err)
		return
	}
	message := "OpenAbstractions could not connect this app."
	switch result.Outcome {
	case applications.ConnectOutcomeApplied, applications.ConnectOutcomeUnchanged:
	default:
		p.appConnectStopped(name, title)
	}
	switch result.Outcome {
	case applications.ConnectOutcomeApplied:
		message = title + " is connected."
	case applications.ConnectOutcomeUnchanged:
		message = "The app's permissions stayed the same."
	case applications.ConnectOutcomeConflict:
		message = "The app changed. Review its current requests."
	}
	panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: message})
}

// appTurnOnRemoved turns on an app the person turned off through its
// removal. The runtime registers an installed integration again in the same
// call; any other app's next registration applies. An agent's enrollment
// is the runtime's, in the same call. It reports whether it answered: an app without a removal is left
// to the caller, and so is an agent whose removal could not be read.
func (p *servicePanel) appTurnOnRemoved(w http.ResponseWriter, ctx context.Context, name string, agent bool) bool {
	operator, err := appRemovedOperator(p, ctx)
	var removed *applications.Removal
	if err == nil {
		removed, err = removalOf(ctx, operator, name)
	}
	if err != nil && agent {
		slog.Warn("app page: could not read whether the app was turned off", "app", name, "cause", panelErrorCause(err), "error", err.Error())
		return false
	}
	var result applications.ConnectResult
	if err == nil && removed != nil {
		result, err = operator.ConnectRemoval(ctx, name, removed.Revision)
	}
	if err != nil {
		slog.Warn("app page: could not turn on", "app", name, "cause", panelErrorCause(err), "error", err.Error())
		p.appConnectStopped(name, "")
		panelError(w, err)
		return true
	}
	if removed == nil {
		return false
	}
	title := shownAppTitle(name, removed.Title, removed.Program)
	if title == "" {
		title = name
	}
	if result.Outcome != applications.ConnectOutcomeApplied && result.Outcome != applications.ConnectOutcomeUnchanged {
		slog.Warn("app page: could not turn on", "app", name, "cause", result.Outcome.String(), "reason", result.Reason)
		p.appConnectStopped(name, title)
		panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: title + " was not turned on. Try again."})
		return true
	}
	switch {
	case result.Revision != "":
		panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: title + " is connected."})
	default:
		panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: title + " turns on the next time you open it.", Later: true})
	}
	return true
}

// removalOf finds the person's removal of the app named name, or nil.
func removalOf(ctx context.Context, operator removedAppsOperator, name string) (*applications.Removal, error) {
	for cursor := ""; ; {
		page, err := operator.RemovalsForPerson(ctx, cursor)
		if err != nil {
			return nil, err
		}
		if page.Outcome != applications.OutcomePage {
			return nil, errors.New("removals read " + page.Outcome.String())
		}
		for i := range page.Removals {
			if page.Removals[i].Application == name {
				return &page.Removals[i], nil
			}
		}
		if page.Cursor == "" {
			return nil, nil
		}
		cursor = page.Cursor
	}
}

// appConnectStopped writes the Activity line of a Connect that did not
// connect, naming the app by title, the title in its record. A record that
// could not be read names it by its registered name and writes a log line.
func (p *servicePanel) appConnectStopped(name, title string) {
	if title == "" {
		slog.Warn("the Activity line of {app}'s stopped Connect names the app by its registered name: its title is unreadable", "component", "app page", "app", name)
		title = name
	}
	p.appActivity.add(applicationActivity{App: title, What: "Connect stopped. OpenAbstractions couldn't connect " + title + ".", Outcome: "Couldn't connect"})
}

// appConnectChange names what differs between the entry the page showed and
// the entry read for Connect; empty when they match.
func appConnectChange(native *nativeApplications, entry *fwire.ApplicationEntry, body appActionBody) string {
	switch {
	case native == nil:
		return "no native registration"
	case entry == nil || native.revision == "":
		return "entry gone"
	case native.revision != body.Revision:
		return "revision changed"
	case applicationDigest(&entry.Descriptor) != body.Shown:
		return "descriptor changed"
	}
	return ""
}

// appAgentConnectGroup is the Connect group of an agent integration's app
// that requests no permissions: its button runs the agent's enrollment.
func appAgentConnectGroup(name, title string) string {
	if _, agent := appConnectAgent(name); !agent {
		return ""
	}
	return oaGroup("app-connect-section", "Connect "+title, "Connect lets "+title+" send and receive OpenAbstractions messages.",
		oaRow("Connect "+title, "", appConnectButtonHTML+`">Connect</button>`, "app-connect-status"))
}

// appHostMissingMessage is Connect's answer while host, the program an
// agent integration connects, is not installed.
func appHostMissingMessage(host string) string { return "Install " + host + " first, then connect." }

// appTurnOnAgent is Turn on of an agent integration without requests: the
// runtime's operator@1 Connect at the revision of the app's row, which
// completes the name, requests and enrollment and writes the app's
// settings. An app whose row reads app_missing asks for the app first.
func (p *servicePanel) appTurnOnAgent(w http.ResponseWriter, ctx context.Context, name string, party setup.AgentParty) {
	title, _ := integrations.TitleOf(integrations.HelperOf(string(party)))
	states, err := appStates(ctx)
	if err != nil {
		slog.Warn("app page: could not turn on", "app", name, "cause", panelErrorCause(err), "error", err.Error(), "step", "read state")
		p.appConnectStopped(name, title)
		panelError(w, err)
		return
	}
	var row applications.ApplicationConnection
	found := false
	for _, state := range states {
		if state.Application == name {
			row, found = state, true
			break
		}
	}
	if !found {
		slog.Warn("app page: could not turn on", "app", name, "cause", "unavailable", "reason", "no_row")
		p.appConnectStopped(name, title)
		panelJSON(w, appActionReply{Outcome: applications.ConnectOutcomeUnavailable.String(), Message: "OpenAbstractions could not connect this app."})
		return
	}
	if row.State == applications.ConnectionStateAppMissing {
		slog.Warn("app page: could not connect", "app", name, "cause", "unavailable", "reason", "host_missing")
		p.appConnectStopped(name, title)
		panelJSON(w, appActionReply{Outcome: applications.ConnectOutcomeUnavailable.String(), Message: appHostMissingMessage(title)})
		return
	}
	operator, err := appRemovedOperator(p, ctx)
	var result applications.ConnectResult
	if err == nil {
		result, err = operator.ConnectRemoval(ctx, name, row.Revision)
	}
	if err != nil {
		slog.Warn("app page: could not turn on", "app", name, "cause", panelErrorCause(err), "error", err.Error())
		p.appConnectStopped(name, title)
		panelError(w, err)
		return
	}
	if row.Title != "" {
		title = integratedApp(row.Title)
	}
	message := "OpenAbstractions could not connect this app."
	switch result.Outcome {
	case applications.ConnectOutcomeApplied, applications.ConnectOutcomeUnchanged:
		message = title + " is connected."
	case applications.ConnectOutcomeConflict:
		message = "The app changed. Review its current requests."
	}
	if result.Outcome != applications.ConnectOutcomeApplied && result.Outcome != applications.ConnectOutcomeUnchanged {
		slog.Warn("app page: could not turn on", "app", name, "cause", result.Outcome.String(), "reason", result.Reason)
		p.appConnectStopped(name, title)
	}
	panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: message})
}

// appHostName names the program an agent integration runs inside.
func appHostName(entry fwire.ApplicationEntry) string {
	return integratedApp(appEntryTitle(entry))
}

// integratedApp is the app a row's title is about: an integration's title
// without the words that name the integration, and any other title whole.
func integratedApp(title string) string {
	return strings.TrimPrefix(strings.TrimSuffix(title, " integration"), "OpenAbstractions for ")
}

// appConnectAgent is the agent integration of an app: the app named by an
// integration or by its helper. Its app-page Connect also requests the
// enrollment, through the same owner the agent's connection page uses.
func appConnectAgent(name string) (setup.AgentParty, bool) {
	if e, ok := integrations.Named(name); ok {
		return setup.AgentParty(e.Name), true
	}
	if e, ok := integrations.ForHelper(name); ok {
		return setup.AgentParty(e.Name), true
	}
	return "", false
}

type agentEnrollmentObserverKey struct{}

// observeAgentEnrollment reports one enroll stage to the observer in ctx,
// when there is one.
func observeAgentEnrollment(ctx context.Context, stage string, attrs map[string]string) {
	if observe, ok := ctx.Value(agentEnrollmentObserverKey{}).(func(string, map[string]string)); ok {
		observe(stage, attrs)
	}
}

// appConnectAskingLine is what the person reads while the question of an
// enrollment this Panel started waits for an answer.
const appConnectAskingLine = "Answer the question OpenAbstractions shows to finish connecting."

// appConnectAskingRun is the enrollments this Panel runs for one app; ended
// closes when the last of them returns.
type appConnectAskingRun struct {
	count int
	ended chan struct{}
}

var (
	appConnectAskingMu   sync.Mutex
	appConnectAskingRuns = map[string]*appConnectAskingRun{}
)

func appConnectAskingMark(name string, delta int) {
	appConnectAskingMu.Lock()
	defer appConnectAskingMu.Unlock()
	run := appConnectAskingRuns[name]
	if run == nil {
		run = &appConnectAskingRun{ended: make(chan struct{})}
		appConnectAskingRuns[name] = run
	}
	if run.count += delta; run.count <= 0 {
		delete(appConnectAskingRuns, name)
		close(run.ended)
	}
}

// appConnectAsking says whether an enrollment for name still runs.
func appConnectAsking(name string) bool {
	appConnectAskingMu.Lock()
	defer appConnectAskingMu.Unlock()
	return appConnectAskingRuns[name] != nil
}

// appConnectAnswered returns when no enrollment for name runs any more, or
// when the page that asked is gone.
func appConnectAnswered(ctx context.Context, name string) {
	appConnectAskingMu.Lock()
	run := appConnectAskingRuns[name]
	appConnectAskingMu.Unlock()
	if run == nil {
		return
	}
	select {
	case <-run.ended:
	case <-ctx.Done():
	}
}
