package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/grants"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/remote"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsclient "github.com/openabstractions/abstraction-rights/go/client"
	routerservice "github.com/openabstractions/abstraction-router/go/service"
)

// grantVerb is the first-use verb the grants' definition gives an action,
// so the Panel and the question read the same words from one place.
func grantVerb(action string) string {
	for _, resource := range []string{"", "abstraction.router/inventory"} {
		if verb, _, ok := grants.FirstUseWords(action, resource); ok {
			return verb
		}
	}
	return action
}

// personPhrase is the shared words a set question reads for action, with
// resource standing for the rule's own; the action itself when none exist.
func personPhrase(action, resource string) string {
	if words, ok := grants.PersonWords(action, resource); ok {
		return words
	}
	return action
}

// rightsActionPlain names every rights action a plain phrase, for the Status
// page's "Show rules" list and its second list of actions no rule names yet
// (task 2026-09-23, third first-time-visitor walkthrough: the list otherwise
// prints raw action names like "abstraction.credentials/holder.manage"). It
// covers every action installationRules (serve/runtime_rights.go) writes,
// worded as a lowercase verb phrase that reads in "Allow <app> to <phrase>?"
// and, capitalized, as a row label (architect ruling 2026-11-09; the nouns
// follow the decided words, D11's "model server" where the wire says host), and every action serve/runtime_*.go registers into
// o.RightsActions beyond those (rights_catalogue_test.go enumerates that
// full catalogue and fails when this map falls behind it, and fails when a
// page's <span title="action">phrase</span> says anything else). An action
// missing here still shows a phrase, oaActionFallback's generic one
// (panel_shell.go), with the raw id in parentheses; the raw name is also
// always carried as a title attribute, so nothing this runtime knows is
// ever shown as only an id.
var rightsActionPlain = map[string]string{
	host.ConfigEditAction:                        "change settings",
	host.ConfigKeyReadAction:                     "read a setting",
	host.LogHistoryAction:                        "read the log",
	host.JobSubmitAction:                         "start background work",
	host.JobCancelAction:                         "cancel background work",
	host.JobInventoryAction:                      "see all background work",
	host.ModelLookupAction:                       "look up models",
	routerservice.ActionInventory:                grantVerb(routerservice.ActionInventory),
	routerservice.ActionRoute:                    "choose a model server",
	host.ResourceTableReadAction:                 "see device resources",
	resourceservice.ActionHold:                   "hold a device resource",
	resourceservice.ActionYield:                  "yield a device resource",
	credentials.ActionManage:                     "manage saved credentials",
	credentials.ActionRead:                       "list saved credentials",
	credentials.ActionSecretRead:                 "read saved secret value",
	credentials.ActionSecretCreate:               "create saved secret",
	credentials.ActionSecretRotate:               "rotate saved secret value",
	credentials.ActionSecretRevoke:               "revoke saved secret",
	credentials.ActionSecretMetadataRead:         "read saved secret details",
	inference.ActionHostManage:                   "manage model servers",
	inference.ActionKeyIssue:                     "issue model keys",
	inference.ActionAuditRead:                    "read model use history",
	inference.ActionComplete:                     grantVerb(inference.ActionComplete),
	"abstraction.inference/selection.manage":     "choose models for its own requests",
	"abstraction.inference/selection.manage_for": "choose models for other apps and the account default",
	"abstraction.facade/application.manage":      "manage apps",
	"abstraction.facade/provider.manage":         "manage providers",
	// abstraction.credentials/apply, abstraction.storage/inventory.provide,
	// the three actions below (task 2026-09-23, sixth first-time visitor,
	// finding 2) and every abstraction.facade/application.* and
	// abstraction.storage/* action below it are named by their exact string
	// for the same reason as the two facade actions above: each is declared
	// in serve, a main package the monitor package cannot import
	// (credentials.go's setApplyRule, provider_inventory.go's
	// ActionInventoryProvide, applications.go's ActionApplication*,
	// runtime_inventory.go's inventoryReadAction, runtime_lending.go's
	// ActionLend). rights_catalogue_test.go's servePackageActions repeats
	// this same list, in sync by hand for the same reason.
	"abstraction.credentials/apply":         "use saved credentials",
	"abstraction.storage/inventory.provide": "provide a model list",
	"abstraction.storage/inventory.read":    "read the model list",
	"abstraction.storage/lend":              "run its models in an engine",
	// abstraction-storage/go's BorrowAction, enforced by residencyd.
	"abstraction.storage/borrow":              "borrow model memory",
	"abstraction.facade/application.read":     "see the app list",
	"abstraction.facade/application.announce": "say when it is running",
	"abstraction.facade/application.activate": "start apps",
	// Named by the register account-wide default (abstraction-rights
	// account_defaults.go, RIGHTS-R22).
	"abstraction.facade/application.register_self": "add itself to Apps",
	// The four actions below are abstraction-rights/go's own generic
	// catalogue (rwire.ResourceActions, rights_catalogue_test.go), imported
	// there rather than named by a per-capability constant: no capability
	// package here exports these four as named constants of its own.
	"abstraction.storage/content.read":    "read stored content",
	"abstraction.storage/content.write":   "save stored content",
	"abstraction.storage/content.observe": "watch stored content",
	"abstraction.storage/content.remove":  "remove stored content",
	// abstraction.asks/question.ask (abstraction-asks/go's own
	// ResourceActions) has no named Go constant of its own either.
	"abstraction.asks/question.ask":      "ask you questions",
	"abstraction.asks/question.answer":   "answer questions",
	"abstraction.asks/notification.post": "send you notifications",
	// The actions below take the set question's shared words.
	"abstraction.download/operation.restart":            personPhrase("abstraction.download/operation.restart", ""),
	"abstraction.download/operator.read":                personPhrase("abstraction.download/operator.read", ""),
	"abstraction.download/partial.delete":               personPhrase("abstraction.download/partial.delete", ""),
	"abstraction.download/schedule.raise":               personPhrase("abstraction.download/schedule.raise", ""),
	"abstraction.storage/holds.manage":                  personPhrase("abstraction.storage/holds.manage", ""),
	"abstraction.storage/operator.read":                 personPhrase("abstraction.storage/operator.read", ""),
	"abstraction.router/resident.load":                  personPhrase("abstraction.router/resident.load", ""),
	"abstraction.router/resident.unload":                personPhrase("abstraction.router/resident.unload", ""),
	"abstraction.resource/lend":                         personPhrase("abstraction.resource/lend", ""),
	"abstraction.facade/remote.serve":                   personPhrase("abstraction.facade/remote.serve", ""),
	"abstraction.facade/application.message_full_tools": personPhrase("abstraction.facade/application.message_full_tools", ""),
	"abstraction.facade/application.message_interrupt":  personPhrase("abstraction.facade/application.message_interrupt", ""),
	"abstraction.facade/application.message_retain":     personPhrase("abstraction.facade/application.message_retain", ""),
	"abstraction.facade/application.message_start":      personPhrase("abstraction.facade/application.message_start", ""),
	"abstraction.facade/application.message":            "send messages to other apps",
	"abstraction.facade/application.receive":            "receive messages under a name",
	"abstraction.facade/command.read":                   personPhrase("abstraction.facade/command.read", "app:another app"),
	"abstraction.facade/command.reveal":                 personPhrase("abstraction.facade/command.reveal", "app:another app"),
	"abstraction.facade/command.propose":                personPhrase("abstraction.facade/command.propose", "app:another app"),
	"abstraction.facade/command.edit":                   personPhrase("abstraction.facade/command.edit", "app:another app"),
	"abstraction.facade/command.commit":                 personPhrase("abstraction.facade/command.commit", "app:another app"),
	"abstraction.facade/command.spend":                  personPhrase("abstraction.facade/command.spend", "app:another app"),
	"abstraction.facade/command.destroy":                personPhrase("abstraction.facade/command.destroy", "app:another app"),
	"abstraction.facade/command.send":                   personPhrase("abstraction.facade/command.send", "app:another app"),
}

// rightsEdit is one conditional policy change the person made in the panel.
// Account and program name the administrative target; they prove nothing about
// the panel or the target program.
type rightsEdit struct {
	Edit            string `json:"edit"`
	Revision        string `json:"revision"`
	Account         string `json:"account"`
	Program         string `json:"program"`
	Action          string `json:"action"`
	Resource        string `json:"resource"`
	Permit          bool   `json:"permit"`
	TTLMS           int64  `json:"ttl_ms,omitempty"`
	Why             string `json:"why,omitempty"`
	ResourceProfile string `json:"resource_profile,omitempty"`
	Scope           string `json:"scope,omitempty"`
	CredentialName  string `json:"credential_name,omitempty"`
	BundleRef       string `json:"bundle_ref,omitempty"`
	BundleOriginID  string `json:"bundle_origin_id,omitempty"`
}

func rightsText(s string, max int) bool {
	return len(s) > 0 && len(s) <= max && utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

// policyRuleView is one listed rule plus who set it, read individually
// through the same operator: ListPolicyContext's bulk page carries no
// provenance of its own (rightsclient.PolicyRule has no SetBy), while
// ReadRuleContext's single-rule record does. Field names match
// rightsclient.PolicyRule/PolicyPage's own (untagged, so their Go field name
// is the wire name) so the existing list rendering keeps working unchanged.
type policyRuleView struct {
	Subject  rightsclient.Subject
	Action   string
	Resource string
	Permit   bool
	SetBy    *rightsclient.Subject `json:"SetBy,omitempty"`
	SetAt    string                `json:"SetAt,omitempty"`
	Why      string                `json:"Why,omitempty"`
	Expires  string                `json:"Expires,omitempty"`
	Expired  bool                  `json:"Expired"`
	// Stale marks an Allow on a host that decides nothing now: it was
	// bound to a host registration that no longer serves (staleHosts).
	Stale    bool              `json:"Stale,omitempty"`
	Selector *selectorRuleView `json:"Selector,omitempty"`
	// Sentence names the sender and receiver in a saved agent message rule.
	// Removed is the confirmation shown when that rule is removed.
	Sentence string `json:"Sentence,omitempty"`
	Removed  string `json:"Removed,omitempty"`
	// Warning is the script-host warning's sentence beside an Allow that
	// lets a script host use the person's models (architect ruling 40).
	Warning string `json:"Warning,omitempty"`
	// Label and Caption are the row's words when a shared definition
	// words it (rule_words.go); Also lists the further rules the row
	// stands for.
	Label   string    `json:"Label,omitempty"`
	Caption string    `json:"Caption,omitempty"`
	Also    []ruleRef `json:"Also,omitempty"`
}

// scriptHostRuleWarning is the sentence of asks.ScriptHostWarning for an
// Allow on complete whose subject is a script host, and "" for every other
// rule. A selector rule on complete reads the same way.
func scriptHostRuleWarning(rule policyRuleView) string {
	if !rule.Permit || rule.Action != grants.CompleteAction {
		return ""
	}
	_, sentence, _ := asks.ScriptHostWarning(rule.Subject.Program, asks.Publisher{})
	return sentence
}

// messageRuleWords are a saved message pair's row and Remove sentences, in
// the program titler's names; "" for any other rule.
func messageRuleWords(names *programTitler, rule policyRuleView) (string, string) {
	receiver, ok := strings.CutPrefix(rule.Resource, applicationResource(""))
	if rule.Action != grants.ApplicationMessageAction || !rule.Permit || rule.Selector != nil || !ok || receiver == "" || strings.ContainsAny(receiver, "/:") {
		return "", ""
	}
	sender := programReasonName(names, rule.Subject.Program)
	title, found := names.applicationTitle(receiver)
	if !found {
		title = receiver
	}
	return grants.MessagePermissionRow(sender, title), grants.MessagePermissionRemoved(sender, title)
}

// Target bytes stay in the native adapter. Known owning codecs expose only
// safe target metadata; unknown profiles remain opaque and view-only.
type selectorRuleView struct {
	Permission rwire.PermissionKey
	Scope      string
	Name       string `json:"Name,omitempty"`
	Target     string
	Editable   bool
	CanGrant   bool
	Origin     *bundleOriginView `json:"Origin,omitempty"`
}

type bundleOriginView struct {
	ID            string
	BundleRef     string
	Digest        string
	Members       []selectorRuleView
	LinkedMembers []selectorRuleView
	Original      int
	Remaining     int
	State         string
}

type permissionDefinitionView struct {
	rwire.SelectorPermissionDefinition
	Editable       bool
	CodecAvailable bool
}

type permissionBundleView struct {
	rwire.PermissionBundleDefinition
	Editable bool
}

type selectorEditView struct {
	Outcome      string
	Revision     string
	Current      []policyRuleView
	BundleOrigin *bundleOriginView `json:"BundleOrigin,omitempty"`
}

func presentSelectorEdit(edit rwire.SelectorEdit) selectorEditView {
	view := selectorEditView{Outcome: edit.Outcome.String(), Revision: edit.Revision, Current: []policyRuleView{}}
	now := time.Now()
	for _, record := range edit.Current {
		selector := presentSelector(record.Rule.Selection)
		setter := record.SetBy
		row := policyRuleView{Subject: record.Rule.Subject, Action: record.Rule.Selection.Permission.Action, Resource: selector.Target, Permit: record.Rule.Permit, SetBy: &setter, SetAt: record.SetAt, Why: record.Why, Expires: record.Expires, Selector: &selector}
		if record.Expires != "" {
			at, err := time.Parse(time.RFC3339Nano, record.Expires)
			row.Expired = err != nil || !at.After(now)
		}
		view.Current = append(view.Current, row)
	}
	if edit.BundleOrigin != nil {
		origin := edit.BundleOrigin
		view.BundleOrigin = &bundleOriginView{ID: origin.ID, BundleRef: origin.Expansion.BundleRef, Digest: origin.Expansion.DefinitionDigest, Original: len(origin.Expansion.Selections), State: "original expansion; current rules are listed separately"}
		for _, selection := range origin.Expansion.Selections {
			view.BundleOrigin.Members = append(view.BundleOrigin.Members, presentSelector(selection))
		}
	}
	return view
}

type policyPageView struct {
	Outcome  string
	Revision string
	Catalog  []string
	// ActionPlain names known actions in plain words (rightsActionPlain),
	// sent alongside Catalog and Rules so the page never has to guess a
	// phrase for a raw action name it did not itself invent.
	ActionPlain       map[string]string
	Descriptions      map[string]rightsclient.DescribedAction `json:"Descriptions,omitempty"`
	Rules             []policyRuleView
	Next              string
	Complete          bool
	SelectorAvailable bool
	SelectorStatus    string                     `json:"SelectorStatus,omitempty"`
	Definitions       []permissionDefinitionView `json:"Definitions,omitempty"`
	// Names titles the page's programs (program_titles.go): OpenAbstractions'
	// own by product name, registered apps by their registered title.
	Names   map[string]string      `json:"Names,omitempty"`
	Bundles []permissionBundleView `json:"Bundles,omitempty"`
}

// presentPolicyPage enriches a listed page with who set each rule (task
// 2026-09-23, "Show rules": each rule renders as "<plain phrase>: allowed for
// <program>, set at installation"). One extra read per listed rule, bounded to
// the page's own limit (at most 16 here), over the same resolved operator.
func presentPolicyPage(ctx context.Context, operator *rightsclient.Operator, page rightsclient.PolicyPage) policyPageView {
	view := policyPageView{Outcome: page.Outcome.String(), Revision: page.Revision, Catalog: page.Catalog, ActionPlain: rightsActionPlain, Next: page.Next, Complete: page.Complete, Rules: []policyRuleView{}}
	stale := staleHosts{explain: operator, serving: panelServingHosts(ctx)}
	for _, rule := range page.Rules {
		row := policyRuleView{Subject: rule.Subject, Action: rule.Action, Resource: rule.Resource, Permit: rule.Permit}
		if read, err := operator.ReadRuleContext(ctx, rule.Subject, rule.Action, rule.Resource); err == nil && read.Revision == page.Revision && read.Record != nil {
			setBy := read.Record.SetBy
			row.SetBy, row.SetAt, row.Why, row.Expires = &setBy, read.Record.SetAt, read.Record.Why, read.Record.Expires
			row.Expired = read.Outcome.String() == "expired"
		}
		stale.mark(ctx, &row)
		view.Rules = append(view.Rules, row)
	}
	return view
}

// ruleExplainer is the rights operator's decision explanation.
type ruleExplainer interface {
	ExplainForContext(ctx context.Context, subject rightsclient.Subject, action, resource string) (rwire.DecisionExplanation, error)
}

// staleHosts marks saved Allows whose host registration changed. A host
// permit is bound to the registration it was granted for. Rights reads it
// not_granted in two cases: the registry turned the host off, and the
// person's Allow still holds for when it is on again; or the host serves
// another registration, and the Allow decides nothing until the person
// answers again. Only the second is stale. A failed read leaves the row as
// saved.
type staleHosts struct {
	explain ruleExplainer
	serving func(name string) bool
}

func (s staleHosts) mark(ctx context.Context, row *policyRuleView) {
	name, host := strings.CutPrefix(row.Resource, "host:")
	if s.explain == nil || s.serving == nil || !host || !row.Permit || row.Expired || row.Selector != nil || !s.serving(name) {
		return
	}
	out, err := s.explain.ExplainForContext(ctx, row.Subject, row.Action, row.Resource)
	row.Stale = err == nil && out.Outcome == rwire.DecisionOutcomeNotGranted
}

// panelServingHosts reads the registry's declarations once, on the first
// host it is asked about: a listed host the registry has not turned off
// serves. A failed read serves none, which leaves every Allow as saved.
var panelServingHosts = func(ctx context.Context) func(string) bool {
	var once sync.Once
	serving := map[string]bool{}
	return func(name string) bool {
		once.Do(func() {
			registry, err := panelMachine().ResolveRegistry(ctx, facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				return
			}
			list, err := registry.WithContext(ctx).Declarations()
			if err != nil {
				return
			}
			for _, state := range list.Declarations {
				if state.Readiness != fwire.DeclarationReadinessDisabled {
					serving[state.Declaration.Name] = true
				}
			}
		})
		return serving[name]
	}
}

// rightsProgram is a program a Panel rule edit may name: a native program
// path or package family, or a publisher subject (rights RIGHTS-A8).
func rightsProgram(program string) bool {
	return identity.ValidSubjectProgram(program) || identity.ValidPublisherSubject(program)
}

func (e rightsEdit) valid() bool {
	if e.typed() {
		return e.validSelectorEdit()
	}
	target := rightsText(e.Revision, 128) && rightsText(e.Account, 128) && rightsText(e.Program, 4096) &&
		rightsText(e.Action, 128) && rightsText(e.Resource, 1024)
	switch e.Edit {
	case "set":
		return target && rightsProgram(e.Program) && e.lifetimeValid() && (e.Why == "" || rightsText(e.Why, 256))
	case "revoke":
		// A paired PC's permit is revoked by its pinned subject from the
		// Activity row it woke a conversation in (VISION 2026-10-31); only the
		// person's question grants it, so the Panel sets none.
		return target && (rightsProgram(e.Program) || remote.ValidSubjectProgram(e.Program)) && !e.Permit && e.TTLMS == 0 && e.Why == ""
	}
	return false
}

// lifetimeValid bounds a set edit's lifetime. An Allow saved from the Panel
// lasts until the person removes it (architect ruling 31(b) of 2026-11-24,
// the owner's answer of 2026-11-22), so an Allow carries no lifetime. A Block
// may keep one: the App page's switch carries a timed rule's remaining time
// onto the Block it writes.
func (e rightsEdit) lifetimeValid() bool {
	return e.TTLMS >= 0 && e.TTLMS <= 31536000000 && (!e.Permit || e.TTLMS == 0)
}

func (e rightsEdit) typed() bool {
	return e.ResourceProfile != "" || e.BundleRef != "" || e.BundleOriginID != "" || e.Scope != "" || e.CredentialName != ""
}

func (e rightsEdit) selector() (rwire.ResourceSelector, error) {
	kind, ok := rwire.ParseResourceSelectorKind(e.Scope)
	if !ok {
		return rwire.ResourceSelector{}, errors.New("invalid target scope")
	}
	selector := rwire.ResourceSelector{Kind: kind}
	if kind == rwire.ResourceSelectorKindOne {
		target, err := credentials.PrepareCredentialTarget(e.CredentialName)
		if err != nil {
			return rwire.ResourceSelector{}, err
		}
		selector.Target = target
	} else if e.CredentialName != "" {
		return rwire.ResourceSelector{}, errors.New("all scope has no individual name")
	}
	return selector, nil
}

func (e rightsEdit) validSelectorEdit() bool {
	if !rightsText(e.Revision, 128) || !rightsText(e.Account, 128) || !rightsText(e.Program, 4096) || !rightsProgram(e.Program) || e.Resource != "" {
		return false
	}
	if e.Edit == "remove_bundle" {
		return rightsText(e.BundleOriginID, 128) && e.BundleRef == "" && e.ResourceProfile == "" && e.Action == "" && e.Scope == "" && e.CredentialName == "" && !e.Permit && e.TTLMS == 0 && e.Why == ""
	}
	if e.BundleOriginID != "" {
		return false
	}
	if _, err := e.selector(); err != nil {
		return false
	}
	if e.BundleRef != "" {
		if e.BundleRef != credentials.FullControlBundle || e.Edit != "set" || !e.Permit || e.Action != "" || e.ResourceProfile != "" {
			return false
		}
	} else if !editableCredentialPermission(rwire.PermissionKey{Action: e.Action, ResourceProfile: e.ResourceProfile}) {
		return false
	}
	switch e.Edit {
	case "set":
		return e.lifetimeValid() && (e.Why == "" || rightsText(e.Why, 256))
	case "revoke":
		return !e.Permit && e.TTLMS == 0 && e.Why == ""
	}
	return false
}

func selectorUnsupported(err error) bool {
	var resolution *facade.ResolutionError
	var service *rightsclient.ServiceError
	return errors.As(err, &resolution) && string(resolution.Status) == "incompatible" || errors.As(err, &service) && service.Code == rwire.ServiceErrorCodeUnknownMethod
}

type credentialNamesView struct {
	Outcome  string
	Names    []string
	Next     string
	Complete bool
}

// Suggestions project public Holder.List metadata. The Credentials owner
// defines supported saved kinds; this list supplies no membership or grant.
func presentCredentialNames(page cwire.MetadataPage) credentialNamesView {
	view := credentialNamesView{Outcome: page.Outcome.String(), Names: []string{}, Next: page.Next, Complete: page.Complete}
	if page.Outcome == cwire.PageOutcomePage {
		for _, record := range page.Records {
			if credentials.SavedSecretKind(record.Kind) {
				view.Names = append(view.Names, record.Name)
			}
		}
	}
	return view
}

// rights lists the decision policy and applies conditional grants, denies and
// revocations through the resolved operator service. The service's operator
// authorization decides whether this panel may act; typed outcomes are returned
// unchanged. Resolution and transport failures report unavailability.
func (p *servicePanel) rights(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" && r.Method != "POST" {
		http.Error(w, "GET or POST required", 405)
		return
	}
	var edit rightsEdit
	if r.Method == "POST" {
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		decoder.DisallowUnknownFields()
		decodeErr := decoder.Decode(&edit)
		var extra any
		if decodeErr != nil || decoder.Decode(&extra) != io.EOF || !edit.valid() {
			http.Error(w, "invalid rights edit", 400)
			return
		}
	} else if cursor := r.URL.Query().Get("cursor"); len(cursor) > 256 || !utf8.ValidString(cursor) {
		http.Error(w, "invalid rights cursor", 400)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	if r.Method == "GET" && r.URL.Query().Get("credential_names") == "1" {
		holder, err := panelMachine().ResolveCredentialsHolder(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			panelError(w, err)
			return
		}
		page, err := holder.WithContext(ctx).List(r.URL.Query().Get("cursor"), 32)
		if err != nil {
			panelError(w, err)
			return
		}
		panelJSON(w, presentCredentialNames(page))
		return
	}
	if edit.typed() {
		p.editSelectorRights(ctx, w, edit)
		return
	}
	operator, err := panelMachine().ResolveRightsOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	if edit.Edit != "" {
		p.logAction(ctx, "rights."+edit.Edit, map[string]string{"rights.revision": edit.Revision, "rights.action": edit.Action})
	}
	subject := rightsclient.Subject{Account: edit.Account, Program: edit.Program}
	if edit.Edit == "" {
		page, err := operator.ListPolicyContext(ctx, r.URL.Query().Get("cursor"), 16)
		if err != nil {
			panelError(w, err)
			return
		}
		view := presentPolicyPage(ctx, operator, page)
		if page.Outcome.String() == "page" {
			reader, err := panelMachine().ResolveRightsAuthorization(ctx, facade.Requirements{Scope: facade.ScopeLocal})
			if err != nil {
				panelError(w, err)
				return
			}
			view = joinPolicyDescriptions(ctx, view, reader)
			if view.Outcome == "page" && r.URL.Query().Get("cursor") == "" {
				selectorReader, err := panelMachine().ResolveRightsAuthorizationV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
				if selectorUnsupported(err) {
					view.SelectorStatus = "unsupported"
				} else if err != nil {
					panelError(w, err)
					return
				} else {
					selectorOperator, err := panelMachine().ResolveRightsOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
					if err != nil {
						panelError(w, err)
						return
					}
					view = joinPolicySelectors(ctx, view, selectorReader.WithContext(ctx), selectorOperator)
				}
			}
			// Every program the page shows is titled here, in one batch:
			// rule subjects, who set each rule, and the programs an
			// action description names.
			programs := make([]string, 0, 2*len(view.Rules))
			for _, rule := range view.Rules {
				programs = append(programs, rule.Subject.Program)
				if rule.SetBy != nil {
					programs = append(programs, rule.SetBy.Program)
				}
			}
			for _, described := range view.Descriptions {
				if described.PublishedBy != nil {
					programs = append(programs, described.PublishedBy.Program)
				}
				if described.Description != nil {
					programs = append(programs, described.Description.FeatureApp.Program)
				}
			}
			names := p.programTitler(ctx)
			for _, entry := range names.registered {
				programs = append(programs, entry.Descriptor.Program)
			}
			view.Names = names.names(programs)
			for i := range view.Rules {
				view.Rules[i].Sentence, view.Rules[i].Removed = messageRuleWords(names, view.Rules[i])
				view.Rules[i].Warning = scriptHostRuleWarning(view.Rules[i])
			}
			view.Rules = presentRuleRows(names, view.Rules)
		}
		panelJSON(w, view)
		return
	}
	helper, paired := pairedHelper(ctx, edit.Account, edit.Program, edit.Action)
	write := func(revision string, subject rightsclient.Subject) (rwire.PolicyEdit, error) {
		switch edit.Edit {
		case "set":
			rule := rightsclient.PolicyRule{Subject: subject, Action: edit.Action, Resource: edit.Resource, Permit: edit.Permit}
			if edit.TTLMS != 0 || edit.Why != "" {
				return operator.SetRuleForContext(ctx, revision, rule, time.Duration(edit.TTLMS)*time.Millisecond, edit.Why)
			}
			return operator.SetRuleContext(ctx, revision, rule)
		default:
			return operator.RevokeRuleContext(ctx, revision, subject, edit.Action, edit.Resource)
		}
	}
	result, err := write(edit.Revision, subject)
	if err == nil && paired && result.Outcome == rwire.PolicyEditOutcomeApplied {
		// The row is one app: the helper takes the same answer.
		var second rwire.PolicyEdit
		if second, err = write(result.Revision, rightsclient.Subject{Account: edit.Account, Program: helper}); err == nil {
			result.Revision = second.Revision
		}
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

// Typed edits use only the explicitly resolved @2 operator. The owner codec
// prepares name metadata; no secret reader or legacy write is involved.
func (p *servicePanel) editSelectorRights(ctx context.Context, w http.ResponseWriter, edit rightsEdit) {
	operator, err := panelMachine().ResolveRightsOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	subject := rightsclient.Subject{Account: edit.Account, Program: edit.Program}
	p.logAction(ctx, "rights."+edit.Edit, map[string]string{"rights.revision": edit.Revision, "rights.action": edit.Action, "rights.profile": edit.ResourceProfile})
	var result rwire.SelectorEdit
	helper, paired := "", false
	if edit.Edit != "remove_bundle" && edit.BundleRef == "" {
		helper, paired = pairedHelper(ctx, edit.Account, edit.Program, edit.Action)
	}
	if edit.Edit == "remove_bundle" {
		result, err = operator.RemoveBundleContext(ctx, edit.Revision, subject, edit.BundleOriginID)
	} else {
		selector, selectorErr := edit.selector()
		if selectorErr != nil {
			panelError(w, selectorErr)
			return
		}
		if edit.BundleRef != "" {
			result, err = operator.ApplyBundleContext(ctx, edit.Revision, subject, edit.BundleRef, selector, time.Duration(edit.TTLMS)*time.Millisecond, edit.Why)
		} else {
			selection := rwire.PermissionSelection{Permission: rwire.PermissionKey{Action: edit.Action, ResourceProfile: edit.ResourceProfile}, Selector: selector}
			if edit.Edit == "set" {
				result, err = operator.SetSelectorRuleContext(ctx, edit.Revision, rwire.SelectorRule{Subject: subject, Selection: selection, Permit: edit.Permit}, time.Duration(edit.TTLMS)*time.Millisecond, edit.Why)
			} else {
				result, err = operator.RemoveSelectorRuleContext(ctx, edit.Revision, subject, selection)
			}
			if err == nil && paired && result.Outcome == rwire.PolicyEditOutcomeApplied {
				// The row is one app: the helper takes the same answer.
				also := rightsclient.Subject{Account: edit.Account, Program: helper}
				var second rwire.SelectorEdit
				if edit.Edit == "set" {
					second, err = operator.SetSelectorRuleContext(ctx, result.Revision, rwire.SelectorRule{Subject: also, Selection: selection, Permit: edit.Permit}, time.Duration(edit.TTLMS)*time.Millisecond, edit.Why)
				} else {
					second, err = operator.RemoveSelectorRuleContext(ctx, result.Revision, also, selection)
				}
				if err == nil {
					result.Revision = second.Revision
				}
			}
		}
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, presentSelectorEdit(result))
}
