package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	facade "github.com/openabstractions/abstraction-facade/go"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// The Permissions page's "Defaults for all apps" group (rights RIGHTS-R22,
// RIGHTS-O13; VISION 2026-10-07): one switch per account-wide default the
// runtime configures. A switch writes one SetDefault through the runtime's
// rights operator; the runtime decides, the Panel only presents.

// defaultLabels names each default the runtime configures as its row label;
// defaultPhrases word it inside the sentence a click writes ("Every app may
// now …"). A default the runtime adds later shows its name until it has words
// here.
var defaultLabels = map[string]string{
	"register": "Add itself to Apps",
	"ask":      "Ask you questions",
	"announce": "Say when it is running",
	"notify":   "Send you notifications",
	"download": "Download in the background",
	// A plain statement of what the switch does; it stays on after a fresh
	// install (architect design A), so its caption says where each change
	// shows (agent-ux 2026-11-22).
	"elevated-callers": "Programs run as administrator can do everything without asking",
	// agent-messages has its own group on the Permissions page.
	agentMessagesDefault: "Message each other without asking",
}

// agentMessagesDefault is the runtime's switch for messages between the
// person's kept agents (rights DefaultAgentMessages). The Permissions page
// shows it as its own group, "Messages between agents", after the defaults
// for all apps, which leave it out (AB-1w Panel ruling, 2026-11-09). Its one
// switch reads "Ask me first" and is on while the default is off.
const agentMessagesDefault = "agent-messages"

const (
	agentMessagesCaption    = "Your agents can send each other messages and questions."
	agentMessagesAskLabel   = "Ask me first"
	agentMessagesAskCaption = ""
	agentMessagesAskName    = "Ask before an agent messages another"
)

// defaultCaptions are the captions under a default's label.
var defaultCaptions = map[string]string{
	"elevated-callers": "Every action through OpenAbstractions, except a script using a model. Activity shows each program that did.",
}

var defaultPhrases = map[string]string{
	"register":           "add itself to Apps",
	"ask":                "ask you questions",
	"announce":           "say when it is running",
	"notify":             "send you notifications",
	"download":           "download in the background",
	"elevated-callers":   "change permissions without asking when run as administrator",
	agentMessagesDefault: "message each other without asking",
}

// defaultView is one default as the page draws it.
type defaultView struct {
	Name    string
	Label   string
	Caption string `json:"Caption,omitempty"`
	Phrase  string
	On      bool
	SetBy   *rightsclient.Subject `json:"SetBy,omitempty"`
	SetAt   string                `json:"SetAt,omitempty"`
	// Technical carries the action and resource for Technical details.
	Action        string
	Resource      string
	EveryResource bool
	KeptApps      []defaultKeptApp `json:",omitempty"`
}

type defaultKeptApp struct{ Name, Title string }

func (d defaultView) coversConnectRule(rule rwire.PolicyRule) bool {
	return !d.On && d.Action == rule.Action && (d.EveryResource || d.Resource == rule.Resource)
}

// An off switch can coexist with a saved Connect rule. Read its provenance
// at the same policy revision and name the current registered apps it covers.
func (p *servicePanel) showDefaultConnectApps(ctx context.Context, operator *rightsclient.Operator, runtimeProgram string, view *defaultsView) {
	if !slices.ContainsFunc(view.Defaults, func(d defaultView) bool { return !d.On && d.Action != "" }) {
		return
	}
	revision, all, outcome, err := listRules(ctx, operator)
	if err != nil || outcome != "page" || revision != view.Revision {
		return
	}
	var connected []rwire.PolicyRule
	account := panelAccount(ctx)
	for _, rule := range all {
		if !rule.Permit || rule.Subject.Account != account || !slices.ContainsFunc(view.Defaults, func(d defaultView) bool { return d.coversConnectRule(rule) }) {
			continue
		}
		actual, err := operator.ReadRuleContext(ctx, rule.Subject, rule.Action, rule.Resource)
		if err == nil && actual.Revision == revision && actual.Outcome == rwire.RuleReadOutcomeFound && actual.Record != nil &&
			actual.Record.Why == "connect" && actual.Record.SetBy.Account == account && identity.SameSubjectProgram(actual.Record.SetBy.Program, runtimeProgram) {
			connected = append(connected, rule)
		}
	}
	if len(connected) == 0 {
		return
	}
	registry, err := p.appCommandCallers(ctx)
	if err != nil {
		return
	}
	addressRules := slices.ContainsFunc(connected, func(r rwire.PolicyRule) bool {
		return identity.ValidPublisherSubject(r.Subject.Program) || strings.HasPrefix(r.Subject.Program, identity.PackagedProgramPrefix)
	})
	door, _ := appPanelDoor(ctx)
	local, _ := layout.AccountData()
	for _, app := range registry {
		name := app.Descriptor.Name
		programs := []string{app.Descriptor.Program}
		if door != nil && filepath.IsAbs(local) {
			reading, err := door.ReadPanel(name)
			if err == nil && reading.Outcome == applications.OutcomePage {
				if host, ok := declaredOfficialProgram(reading); ok {
					path := filepath.Join(local, filepath.FromSlash(host.LocalAppData))
					if _, _, publisher, err := identity.VerifyFilePublisher(path, nil); err == nil && publisher == host.Signer {
						programs = append(programs, path)
					}
				}
			}
		}
		if addressRules {
			// A rule saved under a program's address covers the program; a
			// rule saved under its path still covers it too.
			for _, program := range programs {
				if code, proof, err := identity.VerifyFile(program, nil); err == nil {
					if address, ok := identity.ProgramAddress(identity.FactsOfHeldFile(nil, program, code, proof)); ok && !identity.SameSubjectProgram(address, program) {
						programs = append(programs, address)
					}
				}
			}
		}
		for i := range view.Defaults {
			d := &view.Defaults[i]
			if slices.ContainsFunc(connected, func(rule rwire.PolicyRule) bool {
				return d.coversConnectRule(rule) && slices.ContainsFunc(programs, func(program string) bool {
					return program == rule.Subject.Program || identity.SameSubjectProgram(program, rule.Subject.Program)
				})
			}) {
				d.KeptApps = append(d.KeptApps, defaultKeptApp{Name: name, Title: appEntryTitle(app)})
			}
		}
	}
}

type defaultsView struct {
	Outcome  string
	Revision string
	Defaults []defaultView
	// Agents is the agent-messages switch, listed apart from Defaults.
	Agents  *defaultView `json:"Agents,omitempty"`
	Current *defaultView `json:"Current,omitempty"`
	// BoxOwn shows the configured sandbox default separately from the
	// switches, and BoxOwnLabel names its app.
	BoxOwn      bool   `json:"BoxOwn,omitempty"`
	BoxOwnLabel string `json:"BoxOwnLabel,omitempty"`
}

func presentDefault(d rwire.AccountDefault) defaultView {
	label, phrase := defaultLabels[d.Name], defaultPhrases[d.Name]
	if label == "" || phrase == "" {
		label, phrase = d.Name, "use the default "+d.Name
	}
	return defaultView{Name: d.Name, Label: label, Caption: defaultCaptions[d.Name], Phrase: phrase, On: d.On, SetBy: d.SetBy, SetAt: d.SetAt, Action: d.Action, Resource: d.Resource, EveryResource: d.EveryResource}
}

// defaultEdit is one switch turned on the page.
type defaultEdit struct {
	Revision string `json:"revision"`
	Name     string `json:"name"`
	On       bool   `json:"on"`
}

// rightsDefaults lists the defaults (GET) or turns one switch (POST). A
// runtime older than ListDefaults reads "unsupported".
func (p *servicePanel) rightsDefaults(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	if r.Method == "GET" {
		w.Header().Set("Cache-Control", "no-store")
	}
	var edit defaultEdit
	if r.Method == "POST" {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12))
		decoder.DisallowUnknownFields()
		var extra any
		if decoder.Decode(&edit) != nil || decoder.Decode(&extra) != io.EOF || !rightsText(edit.Revision, 128) || !rightsText(edit.Name, 64) {
			http.Error(w, "invalid default edit", 400)
			return
		}
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	machine := panelMachine()
	binding, err := machine.ResolveService(ctx, facade.RightsOperatorContract, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	transport := binding.Transport()
	var process *identity.Process
	if r.Method == "GET" {
		if pinned, err := pinBoxOwnRightsProcess(ctx, transport); err == nil {
			transport, process = pinned, pinned.Server.Process
		}
	}
	operator := rightsclient.NewOperatorWithTransport(transport)
	if r.Method == "GET" {
		page, err := operator.ListDefaultsContext(ctx)
		if selectorUnsupported(err) {
			panelJSON(w, defaultsView{Outcome: "unsupported", Defaults: []defaultView{}})
			return
		}
		if err != nil {
			panelError(w, err)
			return
		}
		view := defaultsView{Outcome: page.Outcome.String(), Revision: page.Revision, Defaults: []defaultView{}}
		for _, d := range page.Defaults {
			shown := presentDefault(d)
			if d.Name == agentMessagesDefault {
				view.Agents = &shown
				continue
			}
			view.Defaults = append(view.Defaults, shown)
		}
		if page.Outcome == rwire.PolicyPageOutcomePage && process != nil {
			view.BoxOwnLabel = configuredBoxOwnPermission(ctx, machine, operator, *process)
			view.BoxOwn = view.BoxOwnLabel != ""
		}
		if page.Outcome == rwire.PolicyPageOutcomePage && transport.Server != nil && transport.Server.Program != "" {
			p.showDefaultConnectApps(ctx, operator, transport.Server.Program, &view)
		}
		panelJSON(w, view)
		return
	}
	state := "off"
	if edit.On {
		state = "on"
	}
	p.logAction(ctx, "rights.default", map[string]string{"rights.revision": edit.Revision, "rights.default": edit.Name, "rights.default.state": state})
	result, err := operator.SetDefaultContext(ctx, edit.Revision, edit.Name, edit.On)
	if selectorUnsupported(err) {
		panelJSON(w, defaultsView{Outcome: "unsupported", Defaults: []defaultView{}})
		return
	}
	if err != nil {
		panelError(w, err)
		return
	}
	view := defaultsView{Outcome: result.Outcome.String(), Revision: result.Revision, Defaults: []defaultView{}}
	if result.Current != nil {
		current := presentDefault(*result.Current)
		view.Current = &current
	}
	panelJSON(w, view)
}
