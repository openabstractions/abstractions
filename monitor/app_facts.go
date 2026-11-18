package main

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/probe"
	identity "github.com/openabstractions/abstraction-identity"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
	logwire "github.com/openabstractions/abstraction-logging/go/abstraction/logging"
	resourcewire "github.com/openabstractions/abstraction-resource/go/abstraction/resource"
	"github.com/openabstractions/abstraction-resource/go/instrument"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
)

// The app page's facts (GET /app/<name>/facts): what one registered app
// did and may do, filtered here, on the server, by program identity. A call,
// a rule or an answer belongs to the app when its program is the registered
// program by identity.SameSubjectProgram, so a different spelling or an 8.3
// short alias of the same file still matches. The page shows no program
// path and no raw host: a call names its model and its server's registered
// title, or "Model server".

// appCall is one model call the app made, as the page shows it.
type appCall struct {
	Model   string `json:"model"`
	Server  string `json:"server"`
	UnixMs  int64  `json:"unixMs"`
	Outcome string `json:"outcome"`
}

// appFacts is the reply. Each part carries its own outcome, so one service
// being unavailable leaves the others shown.
type appFacts struct {
	Outcome           string            `json:"outcome"`
	RulesOutcome      string            `json:"rulesOutcome"`
	Revision          string            `json:"revision,omitempty"`
	ActionPlain       map[string]string `json:"actionPlain"`
	Rules             []policyRuleView  `json:"rules"`
	CallsOutcome      string            `json:"callsOutcome"`
	Calls             []appCall         `json:"calls"`
	Assistant         *assistantEntry   `json:"assistant,omitempty"`
	AssistantRevision string            `json:"assistantRevision,omitempty"`
	// The account-wide defaults that let this app act today, as the runtime
	// explains its decision (rights RIGHTS-O14). ScriptHost: the runtime
	// keeps the defaults from this program. Subject is the rule a Block for
	// this app writes.
	DefaultsOutcome string                `json:"defaultsOutcome"`
	Defaults        []appDefault          `json:"defaults"`
	ScriptHost      bool                  `json:"scriptHost"`
	Subject         *rightsclient.Subject `json:"subject,omitempty"`
	// SharesCard: the app is a kept OA integration, which holds the graphics
	// card through OpenAbstractions (its hold on card:0 written by the Keep).
	SharesCard bool `json:"sharesCard"`
	// NotAllowed is what the app's manifest asks for that nothing allows
	// yet; each is asked for at its first use.
	NotAllowed []appNotAllowed `json:"notAllowed"`
	// Running is whether the app has a live instance now, so the page's
	// Open/Running button follows an app that stops or that an agent opens.
	Running bool `json:"running"`
	// Started is a server OpenAbstractions started for an app and that still
	// runs (app_started.go): the page shows its line, with Stop when the
	// app's kept manifest declares a starter-only stop.
	Started *appStarted `json:"started,omitempty"`
	// Messages is the app's newest message to or from another app, for
	// Recent activity; empty when the history has none or is unreadable.
	Messages []appMessage `json:"messages"`
}

// appMessage is one message the app sent or received, as a sentence.
type appMessage struct {
	Label  string `json:"label"`
	UnixMs int64  `json:"unixMs"`
}

// integrationHoldWhy is the provenance the runtime writes on a kept OA
// integration's card hold (serve registry_v3_keep_hold.go keptHoldWhy).
const integrationHoldWhy = "integration keep"

// appDefault is one default that applies to the app: its words and the
// exact action and resource a Block for this app denies.
type appDefault struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Action   string `json:"action"`
	Resource string `json:"resource"`
}

// appDefaultsRead is the rights operator surface the defaults read. Tests
// replace appDefaultsReader.
type appDefaultsRead interface {
	ListDefaultsContext(ctx context.Context) (rwire.DefaultPage, error)
	ExplainForContext(ctx context.Context, subject rightsclient.Subject, action, resource string) (rwire.DecisionExplanation, error)
}

var appDefaultsReader = func(ctx context.Context) (appDefaultsRead, error) {
	return panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
}

// appInferenceRead is the inference operator surface the facts read. Tests
// replace appInferenceReader.
type appInferenceRead interface {
	Audit(cursor, maxEntries int64) (iclient.AuditPage, error)
	Hosts() (iclient.HostList, error)
}

var appInferenceReader = func(ctx context.Context) (appInferenceRead, error) {
	c, err := panelMachine().ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return c.WithContext(ctx), nil
}

// appAuditPages bounds the audit read: 32 pages of 64 entries.
const appAuditPages = 32

// sameProgram memoizes identity.SameSubjectProgram against one program, so
// a long audit compares each distinct spelling once.
type sameProgram struct {
	program string
	seen    map[string]bool
}

func (s *sameProgram) is(other string) bool {
	if other == "" {
		return false
	}
	if same, ok := s.seen[other]; ok {
		return same
	}
	same := identity.SameSubjectProgram(s.program, other)
	s.seen[other] = same
	return same
}

func (p *servicePanel) appFacts(w http.ResponseWriter, r *http.Request, name string) {
	if r.Method != http.MethodGet {
		http.Error(w, "GET required", http.StatusMethodNotAllowed)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	apps, err := p.setupApplicationsForPanel(ctx)
	if err != nil {
		panelError(w, err)
		return
	}
	registry, err := apps.Observe(ctx, "", 0)
	if err != nil {
		panelError(w, err)
		return
	}
	var entry *fwire.ApplicationEntry
	for _, listed := range registry.Applications {
		if listed.Descriptor.Name == name && listed.Scope == fwire.ScopeLocal {
			found := listed
			entry = &found
		}
	}
	facts := appFacts{Outcome: "page", ActionPlain: rightsActionPlain, Rules: []policyRuleView{}, Calls: []appCall{}, Defaults: []appDefault{}}
	if entry == nil {
		facts.Outcome = "missing"
		panelJSON(w, facts)
		return
	}
	facts.Running = len(entry.Instances) > 0
	if record, _, ok := readAppStarted(name); ok {
		opener := ""
		if program := appStartedOpener(ctx, name, record); program != "" {
			opener = newProgramTitler(registry.Applications).name(program)
		}
		facts.Started = &appStarted{Line: appStartedLine(appEntryTitle(*entry), record, opener),
			Occurrence: record.Occurrence(), Stop: appStopOffered(ctx, name)}
	}
	mine := &sameProgram{program: entry.Descriptor.Program, seen: map[string]bool{}}
	names := newProgramTitler(registry.Applications)
	names.providers = readProviderDeclarations(ctx)
	p.appRuleFacts(ctx, mine, names, &facts)
	facts.Rules = presentRuleRows(names, facts.Rules)
	appDefaultFacts(ctx, *entry, &facts)
	p.appNotAllowedFacts(ctx, name, &facts)
	p.appCallFacts(ctx, mine, registry, &facts)
	appMessageFacts(ctx, mine, names, &facts)
	panelJSON(w, facts)
}

// appDefaultFacts lists the account-wide defaults that apply to the app as
// the runtime decides them. For each configured default it asks the rights
// operator to explain the app's decision on that default's target
// (RIGHTS-O14, ExplainFor): the same evaluation a decision makes, so a typed
// Block, the app's own rule under any spelling of its program and the switch
// all count as they do when the app acts. A default is listed only where the
// runtime says it is the step that permits; a default the runtime keeps from
// the app (the script-host exclusion) sets ScriptHost. An every-resource
// default is the app's for its own entry, "app:<name>", the resource the
// runtime decides it on (serve applications.go). With the app's rules unread
// the page has no revision for a Block, so no default is listed.
func appDefaultFacts(ctx context.Context, entry fwire.ApplicationEntry, facts *appFacts) {
	d := entry.Descriptor
	facts.Subject = appsRegistrationSubject(probe.Self().Account, d.Program)
	if facts.RulesOutcome != "page" || facts.Subject == nil {
		facts.DefaultsOutcome = "unavailable"
		return
	}
	reader, err := appDefaultsReader(ctx)
	if err != nil {
		facts.DefaultsOutcome = "unavailable"
		return
	}
	page, err := reader.ListDefaultsContext(ctx)
	switch {
	case selectorUnsupported(err):
		facts.DefaultsOutcome = "unsupported"
		return
	case err != nil:
		facts.DefaultsOutcome = "unavailable"
		return
	}
	facts.DefaultsOutcome = page.Outcome.String()
	if facts.DefaultsOutcome != "page" {
		return
	}
	var listed []appDefault
	for _, dflt := range page.Defaults {
		if dflt.Name == agentMessagesDefault {
			// Messages between kept agents are no default for all apps.
			continue
		}
		target := dflt.Resource
		if dflt.EveryResource {
			target = applicationResource(d.Name)
		}
		explained, err := reader.ExplainForContext(ctx, *facts.Subject, dflt.Action, target)
		switch {
		case selectorUnsupported(err):
			facts.DefaultsOutcome = "unsupported"
			return
		case err != nil:
			facts.DefaultsOutcome = "unavailable"
			return
		case explained.Source == nil:
			// A refusal (forbidden, unavailable, invalid) explains nothing.
			facts.DefaultsOutcome = explained.Outcome.String()
			return
		}
		switch *explained.Source {
		case rwire.DecisionSourceAccountDefault:
			if explained.Outcome == rwire.DecisionOutcomePermitted {
				listed = append(listed, appDefault{Name: dflt.Name, Label: presentDefault(dflt).Label, Action: dflt.Action, Resource: target})
			}
		case rwire.DecisionSourceDefaultExcluded:
			facts.ScriptHost = true
		}
	}
	facts.Defaults = append(facts.Defaults, listed...)
	if facts.ScriptHost {
		facts.DefaultsOutcome = "excluded"
	}
}

// appRuleFacts lists this account's rules for the app's program at one
// revision; the answering rule becomes Assistant instead of a row.
func (p *servicePanel) appRuleFacts(ctx context.Context, mine *sameProgram, names *programTitler, facts *appFacts) {
	account := probe.Self().Account
	rules := assistantRuleOperator()
	revision, all, outcome, err := listRules(ctx, rules)
	if err != nil {
		facts.RulesOutcome = "unavailable"
		return
	}
	facts.RulesOutcome = outcome
	if outcome != "page" {
		return
	}
	facts.Revision, facts.AssistantRevision = revision, revision
	stale := staleHosts{serving: panelServingHosts(ctx)}
	if reader, err := appDefaultsReader(ctx); err == nil {
		stale.explain = reader
	}
	for _, rule := range all {
		if rule.Subject.Account != account || !mine.is(rule.Subject.Program) {
			continue
		}
		row := policyRuleView{Subject: rule.Subject, Action: rule.Action, Resource: rule.Resource, Permit: rule.Permit}
		read, readErr := rules.ReadRuleContext(ctx, rule.Subject, rule.Action, rule.Resource)
		if readErr == nil && read.Record != nil {
			setBy := read.Record.SetBy
			row.SetBy, row.SetAt, row.Why, row.Expires = &setBy, read.Record.SetAt, read.Record.Why, read.Record.Expires
			row.Expired = read.Outcome.String() == "expired"
		}
		stale.mark(ctx, &row)
		if rule.Permit && !row.Expired && rule.Action == resourcewire.ActionHold && rule.Resource == instrument.Card0 && row.Why == integrationHoldWhy {
			facts.SharesCard = true
		}
		if rule.Action == asks.AnswerAction && rule.Resource == rights.MetaScopeApps {
			if rule.Permit && !row.Expired {
				facts.Assistant = &assistantEntry{Program: rule.Subject.Program, Name: names.name(rule.Subject.Program), Expires: row.Expires}
			}
			continue
		}
		facts.Rules = append(facts.Rules, row)
	}
}

// appCallFacts reads the model call audit forward from its oldest retained
// entry, keeping the app's calls newest first. A gap restarts at the oldest
// entry still kept.
func (p *servicePanel) appCallFacts(ctx context.Context, mine *sameProgram, registry fwire.ApplicationPage, facts *appFacts) {
	operator, err := appInferenceReader(ctx)
	if err != nil {
		facts.CallsOutcome = "unavailable"
		return
	}
	servers := appServerTitles(ctx, operator, registry, readProviderDeclarations(ctx))
	var cursor int64
	for range appAuditPages {
		page, err := operator.Audit(cursor, 64)
		if err != nil {
			facts.CallsOutcome = "unavailable"
			return
		}
		if page.Outcome == iclient.AuditOutcomeGap && page.Next != cursor {
			cursor, facts.Calls = page.Next, facts.Calls[:0]
			continue
		}
		if page.Outcome != iclient.AuditOutcomePage {
			facts.CallsOutcome = page.Outcome.String()
			return
		}
		for _, e := range page.Entries {
			if mine.is(e.Program) {
				server := servers[e.Host]
				if server == "" {
					server = engineServerTitle(e.Host, false)
				}
				facts.Calls = append(facts.Calls, appCall{Model: e.Model, Server: server, UnixMs: e.UnixMs, Outcome: e.Outcome})
			}
		}
		if page.AtEnd || page.Next == cursor {
			break
		}
		cursor = page.Next
	}
	facts.CallsOutcome = "page"
	slices.SortStableFunc(facts.Calls, func(a, b appCall) int {
		switch {
		case a.UnixMs > b.UnixMs:
			return -1
		case a.UnixMs < b.UnixMs:
			return 1
		}
		return 0
	})
}

// appServerTitles names each configured model server by the registered
// title of the app whose program declared it, and any other server by
// engineServerTitle with its product standing (shippedServer). A server the
// host list does not name has no title here, and the page calls it "Model
// server".
func appServerTitles(ctx context.Context, operator appInferenceRead, registry fwire.ApplicationPage, providers []providerState) map[string]string {
	titles := map[string]string{}
	hosts, err := operator.Hosts()
	if err != nil || hosts.Outcome != iclient.ListOutcomePage {
		return titles
	}
	for _, host := range hosts.Hosts {
		if host.Entry.DeclaredBy != "" {
			for _, listed := range registry.Applications {
				if listed.Scope == fwire.ScopeLocal && identity.SameSubjectProgram(listed.Descriptor.Program, host.Entry.DeclaredBy) {
					titles[host.Entry.Name] = appEntryTitle(listed)
					break
				}
			}
		}
		if titles[host.Entry.Name] == "" {
			titles[host.Entry.Name] = engineServerTitle(host.Entry.Name, shippedServer(host.Entry, providers))
		}
	}
	return titles
}

// shippedServer reports a configured model server's product standing: the
// runtime's standing for the provider declaration of that name
// (shippedProvider). A server no declaration names has none.
func shippedServer(host iclient.HostEntry, providers []providerState) bool {
	for _, state := range providers {
		if state.Declaration.Name == host.Name {
			return shippedProvider(state)
		}
	}
	return false
}

// appMessageFacts finds the app's newest message in the first page of the
// message history the Activity page reads. An unreadable history leaves
// Messages empty and writes one log line.
func appMessageFacts(ctx context.Context, mine *sameProgram, names *programTitler, facts *appFacts) {
	facts.Messages = []appMessage{}
	reader, target, err := messageActivityHistory(ctx)
	if err != nil {
		slog.Warn("the message history is unavailable: {cause}", "component", "app page", "cause", err)
		return
	}
	page, err := reader.Read(target, "", 64, 65536)
	if err != nil || page.Outcome != logwire.HistoryPageOutcomePage {
		slog.Warn("the message history read failed: {cause}", "component", "app page", "cause", err)
		return
	}
	var newest appMessage
	for _, record := range page.Records {
		a := record.Attrs
		if record.Msg != "Application message" || a["oa_message"] != "1" {
			continue
		}
		at, err := strconv.ParseInt(a["accepted_at"], 10, 64)
		if err != nil || at <= newest.UnixMs {
			continue
		}
		other, sent := "", false
		switch {
		case a["from_program"] != "" && mine.is(a["from_program"]):
			other, sent = a["to_program"], true
		case a["to_program"] != "" && mine.is(a["to_program"]):
			other = a["from_program"]
		default:
			continue
		}
		title, known := names.title(other)
		if !known {
			title = "another app"
		}
		label := "Received a message from " + messageActivityLabel(title)
		if sent {
			label = "Sent a message to " + messageActivityLabel(title)
		}
		newest = appMessage{Label: label, UnixMs: at}
	}
	if newest.UnixMs > 0 {
		facts.Messages = append(facts.Messages, newest)
	}
}
