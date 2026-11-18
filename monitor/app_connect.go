package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/grants"
	"github.com/openabstractions/abstraction-storage/go/layout"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// appConnectButtonHTML opens the Connect button up to its revision. The page
// arrives with the button disabled and its script enables it, so every press
// the page accepts has a handler.
const appConnectButtonHTML = `<button id="app-connect" class="oa-primary" disabled data-revision="`

func appConnectGroup(n *nativeApplications) string {
	if n.manifest == nil || n.revision == "" || n.disabled {
		return ""
	}
	var rows []string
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
		caption := resource
		if definition, ok := grants.PermissionDefinition(request.Action); ok {
			caption = definition.Disclosure + " " + resource
		}
		if request.Action != "abstraction.asks/question.ask" && request.Action != grants.NotificationPostAction &&
			(strings.HasPrefix(request.Action, "abstraction.asks/") || strings.HasPrefix(request.Action, "abstraction.rights/")) {
			caption = "Asks you when " + n.manifest.Title + " first uses this."
		}
		rows = append(rows, oaRow(request.Purpose, caption, "", ""))
	}
	if len(rows) == 0 {
		return ""
	}
	caption := "Review the permissions " + n.manifest.Title + " is asking for."
	if n.scriptHost {
		caption = n.manifest.Title + " runs scripts. What you allow here covers any script it runs."
	}
	rows = append(rows, oaRow("Allow these requests", "",
		appConnectButtonHTML+html.EscapeString(n.revision)+`">Connect</button>`, "app-connect-status"))
	return oaGroup("app-connect-section", n.manifest.Title+" asks for permissions", caption, rows...)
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
	if agent && body.Revision == "" {
		// An agent's Connect without requests runs its enrollment alone,
		// once the program it connects is installed for this account.
		if agentHostMissing(ctx, party) {
			title, _ := integrations.TitleOf(integrations.HelperOf(string(party)))
			slog.Warn("app page: could not connect", "app", name, "cause", "unavailable", "reason", "host_missing")
			p.appConnectStopped(name, title)
			panelJSON(w, appActionReply{Outcome: applications.ConnectOutcomeUnavailable.String(), Message: appHostMissingMessage(title)})
			return
		}
	}
	if body.Revision == "" && p.appTurnOnRemoved(w, ctx, name, agent) {
		return
	}
	if agent && body.Revision == "" {
		p.startConnectedAgentEnrollment(ctx, name)
		panelJSON(w, appActionReply{Outcome: applications.ConnectOutcomeApplied.String(), Message: appConnectAskingLine})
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
		log.Printf("app page: Connect answered unknown_method for %s", name)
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
	if result.Outcome == applications.ConnectOutcomeApplied || result.Outcome == applications.ConnectOutcomeUnchanged {
		// The Keep question waits for the person; Connect answers now and
		// the enrollment runs on within the enroll step's own limit.
		p.startConnectedAgentEnrollment(ctx, name)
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
	case applications.ConnectOutcomeUnavailable:
		if result.Reason == "declared_host" {
			message = appHostMissingMessage(appHostName(*entry))
		}
	}
	panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: message})
}

// appTurnOnRemoved turns on an app the person turned off through its
// removal. The runtime registers an installed integration again in the same
// call; any other app's next registration applies. An agent's enrollment
// follows. It reports whether it answered: an app without a removal is left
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
	title := removed.Title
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
	case agent:
		p.startConnectedAgentEnrollment(ctx, name)
		panelJSON(w, appActionReply{Outcome: result.Outcome.String(), Message: appConnectAskingLine})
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
		log.Printf("app page: the Activity line of %s's stopped Connect names the app by its registered name: its title is unreadable", name)
		title = name
	}
	p.appActivity.add(applicationActivity{App: title, What: "Connect stopped. OpenAbstractions couldn't connect " + title + ".", Outcome: "Not connected"})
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

// agentHostMissing reports whether the vendor program party's integration
// binds as its host, the agent_host its kept Panel manifest declares, is
// absent from this account; tests set it.
var agentHostMissing = func(ctx context.Context, party setup.AgentParty) bool {
	official, ok := declaredHostOf(ctx, setup.AppID(party))
	if !ok {
		return false
	}
	local, err := layout.LocalAppData()
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(local, filepath.FromSlash(official.LocalAppData)))
	return errors.Is(err, fs.ErrNotExist)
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

// appConnectEnrollFailures holds, by app name, why the enrollment after
// the last Connect failed. The app page shows it until a later enrollment
// succeeds.
var appConnectEnrollFailures sync.Map

// appConnectEnrollStep is the enroll step that runs after Connect: it holds
// the helper the integration's MSI installed and runs the connection page's
// enroll step.
// Tests replace it.
var appConnectEnrollStep = func(p *servicePanel, ctx context.Context, party setup.AgentParty) (string, error) {
	image, err := prepareAgentConnectionImage(ctx, party, false)
	if err != nil {
		observeAgentEnrollment(ctx, "image", map[string]string{"error": err.Error()})
		return "", err
	}
	defer image.Close()
	observeAgentEnrollment(ctx, "image", map[string]string{"program": image.Program(), "file_key": image.FileKey()})
	return p.enrollAgentImage(ctx, party, image)
}

// enrollAgentImage registers image as party's helper app when it is not yet
// registered and requests its agent enrollment, which raises the Keep
// question "Connect <Title> integration?" and waits for its answer. Every
// agent enrolls through it.
func (p *servicePanel) enrollAgentImage(ctx context.Context, party setup.AgentParty, image heldAgentImage) (string, error) {
	native, err := p.agentEnrollmentForPanel(ctx)
	if err != nil {
		observeAgentEnrollment(ctx, "enrollment_owner", map[string]string{"error": err.Error()})
		return "unknown", err
	}
	client := contextEnrollmentClient{
		read: native.ReadAgentEnrollment,
		set: func(request applications.AgentEnrollmentRequest) (applications.AgentEnrollmentResult, error) {
			return native.SetAgentEnrollment(ctx, request)
		},
	}
	title, _ := integrations.TitleOf(integrations.HelperOf(string(party)))
	return agentConnectionSetup(ctx, image, client, func(ctx context.Context, descriptor fwire.ApplicationDescriptor) (fwire.ApplicationChange, error) {
		directory, err := panelMachine().ResolveApplicationsV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return fwire.ApplicationChange{}, err
		}
		return directory.WithContext(ctx).Register(descriptor)
	}, integrations.HelperOf(string(party)), title+" integration", true, enrollmentFailureFor)
}

// appConnectEnrollments counts the enrollments Connect started that are
// still running; a test waits for them before it ends.
var appConnectEnrollments sync.WaitGroup

// startConnectedAgentEnrollment runs enrollConnectedAgent past the request,
// which answers at once while the Keep question waits for the person.
func (p *servicePanel) startConnectedAgentEnrollment(ctx context.Context, name string) {
	appConnectEnrollments.Add(1)
	appConnectAskingMark(name, 1)
	go func() {
		defer appConnectEnrollments.Done()
		defer appConnectAskingMark(name, -1)
		p.enrollConnectedAgent(context.WithoutCancel(ctx), name)
	}()
}

// enrollConnectedAgent requests the agent enrollment of a connected agent
// integration as its connection page does, which asks the person the Keep
// question for this image when no answer holds. A failure writes a log line
// and shows on the app's page.
func (p *servicePanel) enrollConnectedAgent(ctx context.Context, name string) {
	party, ok := appConnectAgent(name)
	if !ok || name == "" {
		return
	}
	record := func(level slog.Level, stage string, attrs map[string]string) {
		attrs["app"], attrs["stage"] = name, stage
		args := make([]any, 0, 2*len(attrs))
		for k, v := range attrs {
			args = append(args, k, v)
		}
		slog.Log(ctx, level, "app page: agent enrollment after Connect", args...)
		//unchecked: the sink state shows a failed write; standard error keeps the line
		_ = p.log.record(ctx, level, "app page: agent enrollment after Connect", attrs)
	}
	ctx = withAgentEnrollmentObserver(ctx, func(stage string, attrs map[string]string) { record(slog.LevelInfo, stage, attrs) })
	record(slog.LevelInfo, "started", map[string]string{})
	state, err := appConnectEnrollStep(p, ctx, party)
	if err != nil {
		record(slog.LevelWarn, "failed", map[string]string{"error": err.Error()})
		title, _ := integrations.TitleOf(integrations.HelperOf(string(party)))
		cause := agentSetupBlocker(err, title)
		if cause == "" {
			cause = err.Error()
		}
		appConnectEnrollFailures.Store(name, cause)
		return
	}
	appConnectEnrollFailures.Delete(name)
	record(slog.LevelInfo, "done", map[string]string{"state": state})
}

type agentEnrollmentObserverKey struct{}

// withAgentEnrollmentObserver has the enroll step report each stage to
// observe.
func withAgentEnrollmentObserver(ctx context.Context, observe func(stage string, attrs map[string]string)) context.Context {
	return context.WithValue(ctx, agentEnrollmentObserverKey{}, observe)
}

// observeAgentEnrollment reports one enroll stage to the observer in ctx,
// when there is one.
func observeAgentEnrollment(ctx context.Context, stage string, attrs map[string]string) {
	if observe, ok := ctx.Value(agentEnrollmentObserverKey{}).(func(string, map[string]string)); ok {
		observe(stage, attrs)
	}
}

// appConnectEnrollmentNotice is the app page's row for a failed enrollment
// after Connect, or empty.
func appConnectEnrollmentNotice(name string) string {
	cause, ok := appConnectEnrollFailures.Load(name)
	if !ok {
		return ""
	}
	return oaGroup("app-connect-enrollment", "Messaging is not set up", "OpenAbstractions could not finish connecting this app for messages. Press Connect again.",
		oaRow("Cause", cause.(string), "", ""))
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
