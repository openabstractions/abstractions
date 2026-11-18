package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	facade "github.com/openabstractions/abstraction-facade/go"
	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	iclient "github.com/openabstractions/abstraction-inference/go/client"
	router "github.com/openabstractions/abstraction-router/go"
	rclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
	watchcursor "github.com/openabstractions/abstraction-watch/go/cursor"
)

// registryView is one reading of the runtime's catalogue sources: the
// configured and declared hosts, the provider declarations of
// abstraction.facade/registry@1, and the hosts remote runtimes report. Each
// part carries its own outcome or error, so one refusal leaves the others
// readable.
type registryView struct {
	Hosts         iclient.HostList      `json:"hosts"`
	HostsError    string                `json:"hosts_error,omitempty"`
	Providers     fwire.DeclarationList `json:"providers"`
	ProviderError string                `json:"providers_error,omitempty"`
	Remote        []rclient.HostState   `json:"remote"`
	RemoteError   string                `json:"remote_error,omitempty"`
	// EnginePackages carries the Router's current package facts for each local
	// native provider. Its key is the same provider name as in Declarations.
	EnginePackages map[string][]rclient.Engine `json:"engine_packages,omitempty"`
	// Titles reads each declaration by its provider title (providerDisplay),
	// keyed by its name; the name itself stays on the row's details.
	Titles map[string]string `json:"titles"`
	// Paired reports a remote runtime declaration: only then is a failed
	// read of other PCs' providers an error the page shows.
	Paired bool `json:"paired"`
	// Cursor holds the cursors of the page's waits (registrySources), taken
	// before anything was read; the page waits on it for the next change.
	Cursor string `json:"cursor,omitempty"`
	// Unchanged is false in a reading; registryWaitEnded sets it.
	Unchanged bool `json:"unchanged,omitempty"`
}

// registryWaitEnded answers a wait that ended with no change to anything the
// page shows: the cursor to wait on next and no reading.
type registryWaitEnded struct {
	Cursor    string `json:"cursor"`
	Unchanged bool   `json:"unchanged"`
}

// registryRoutes serves the registry page and its reading. Hosts come from the
// resolved abstraction.inference/operator@1, decided as host.manage for this
// Panel; declarations from abstraction.facade/registry@1, decided as
// provider.manage; remote runtimes' hosts from abstraction.router/router@1,
// decided as inventory.read.
func (p *servicePanel) registryRoutes(mux *http.ServeMux, key string) {
	mux.HandleFunc("/registry", panelHTMLPage(key, "registry", "Registry", registryPage))
	mux.HandleFunc("/registry/view", guard(key, p.registryView))
	mux.HandleFunc("/registry/providers", guard(key, p.registryProviders))
	mux.HandleFunc("/registry/programs", guard(key, p.programReviews))
	mux.HandleFunc("/registry/selection", guard(key, p.registrySelection))
}

// registryProviderEdit is the Panel's deliberately narrow provider form. It
// accepts the public Registry declaration fields for a managed native
// provider; hosts and remote runtimes have their own contracts and controls.
type registryProviderEdit struct {
	Edit             string   `json:"edit"`
	Revision         string   `json:"revision"`
	Name             string   `json:"name"`
	Program          string   `json:"program"`
	Arguments        []string `json:"arguments"`
	Endpoint         string   `json:"endpoint"`
	Activation       string   `json:"activation"`
	AuthorizeStartup bool     `json:"authorize_startup"`
	Contracts        []string `json:"contracts"`
	Guarantees       []string `json:"guarantees"`
	Resources        []string `json:"resources"`
	Models           []string `json:"models"`
}

var registryProviderName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
var registryEndpoint = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
var registryCapability = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:@-]{0,255}$`)
var selectionPolicyName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

type registrySelectionCandidate = iwire.SelectionCandidateV2

type registrySelectionEdit struct {
	Edit           string                       `json:"edit"`
	TargetProgram  string                       `json:"target_program"`
	AccountDefault bool                         `json:"account_default"`
	Name           string                       `json:"name"`
	Revision       string                       `json:"revision"`
	Candidates     []registrySelectionCandidate `json:"-"`
}

type registrySelectionResult struct {
	Read   string `json:"read,omitempty"`
	Change string `json:"change,omitempty"`
}

func (e registryProviderEdit) valid() bool {
	if !registryProviderName.MatchString(e.Name) || !rightsText(e.Revision, 128) {
		return false
	}
	if e.Edit == "withdraw" || e.Edit == "turn_on" || e.Edit == "turn_off" {
		return e.Activation == "" && !e.AuthorizeStartup && e.Program == "" && e.Endpoint == "" && len(e.Arguments) == 0 && len(e.Contracts) == 0 && len(e.Guarantees) == 0 && len(e.Resources) == 0 && len(e.Models) == 0
	}
	if e.Edit != "declare" || (e.Activation != "on_demand" && e.Activation != "attach") {
		return false
	}
	if !rightsText(e.Program, 4096) || !filepath.IsAbs(e.Program) || !registryEndpoint.MatchString(e.Endpoint) ||
		len(e.Contracts) == 0 || len(e.Contracts) > 16 || len(e.Arguments) > 64 || len(e.Guarantees) > 16 || len(e.Resources) > 64 || len(e.Models) > 64 {
		return false
	}
	if e.AuthorizeStartup != (e.Activation == "on_demand") {
		return false
	}
	for _, s := range append(append(append(append([]string{}, e.Contracts...), e.Guarantees...), e.Resources...), e.Models...) {
		if !rightsText(s, 256) || !registryCapability.MatchString(s) {
			return false
		}
	}
	for _, a := range e.Arguments {
		if !rightsText(a, 4096) {
			return false
		}
	}
	return true
}

func (e registrySelectionEdit) valid() bool {
	if e.AccountDefault && e.TargetProgram != "" {
		return false
	}
	if e.TargetProgram != "" && (!identity.ValidSubjectProgram(e.TargetProgram) || !filepath.IsAbs(e.TargetProgram)) || !selectionPolicyName.MatchString(e.Name) {
		return false
	}
	switch e.Edit {
	case "read":
		return e.Revision == "" && len(e.Candidates) == 0
	case "effective":
		// What an app without its own policy of this name follows: the
		// selection owner's resolution, read in this Panel's own scope.
		return !e.AccountDefault && e.TargetProgram == "" && e.Revision == "" && len(e.Candidates) == 0
	case "delete":
		return rightsText(e.Revision, 128) && len(e.Candidates) == 0
	case "put":
		if (e.Revision != "" && !rightsText(e.Revision, 128)) || len(e.Candidates) < 1 || len(e.Candidates) > 8 {
			return false
		}
		seen := map[string]bool{}
		for _, c := range e.Candidates {
			if !rightsText(c.Model, 256) || strings.TrimSpace(c.Model) != c.Model {
				return false
			}
			if c.Placement == iwire.CandidatePlacementLocal {
				if c.Credential != "" {
					return false
				}
			} else if c.Placement == iwire.CandidatePlacementHosted {
				if !validCredentialName(c.Credential) {
					return false
				}
			} else {
				return false
			}
			if c.Provider != "" && !registryProviderName.MatchString(c.Provider) {
				return false
			}
			key := c.Placement.String() + "\x00" + c.Model + "\x00" + c.Credential + "\x00" + c.Provider
			if seen[key] {
				return false
			}
			seen[key] = true
		}
		return true
	}
	return false
}

func (p *servicePanel) registryProviders(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", 405)
		return
	}
	var edit registryProviderEdit
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	if err := decoder.Decode(&edit); err != nil || decoder.Decode(new(any)) != io.EOF || !edit.valid() {
		http.Error(w, "invalid registration edit", 400)
		return
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	registry, err := panelMachine().ResolveRegistry(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	var result fwire.DeclarationChange
	switch edit.Edit {
	case "declare":
		activation := fwire.ActivationAttach
		if edit.Activation == "on_demand" {
			activation = fwire.ActivationOnDemand
		}
		declaration := fwire.Declaration{Name: edit.Name, Program: edit.Program, Arguments: edit.Arguments, Endpoint: edit.Endpoint,
			Transport: fwire.DeclarationTransportNative, Contracts: edit.Contracts, Guarantees: edit.Guarantees,
			Resources: edit.Resources, Models: edit.Models, Activation: activation, Role: fwire.DeclarationRoleProvider}
		p.logAction(ctx, "registry.registration.declare", map[string]string{"registration.name": edit.Name, "registration.program": edit.Program, "registration.endpoint": edit.Endpoint, "registration.activation": edit.Activation, "registry.revision": edit.Revision})
		result, err = registry.WithContext(ctx).Declare(edit.Revision, declaration)
	case "withdraw":
		p.logAction(ctx, "registry.registration.withdraw", map[string]string{"registration.name": edit.Name, "registry.revision": edit.Revision})
		result, err = registry.WithContext(ctx).Withdraw(edit.Revision, edit.Name)
	case "turn_on":
		p.logAction(ctx, "registry.registration.turn_on", map[string]string{"registration.name": edit.Name, "registry.revision": edit.Revision})
		result, err = turnOnRegistryProvider(ctx, registry, edit.Name, edit.Revision)
	case "turn_off":
		p.logAction(ctx, "registry.registration.turn_off", map[string]string{"registration.name": edit.Name, "registry.revision": edit.Revision})
		result, err = turnOffRegistryProvider(ctx, registry, edit.Name, edit.Revision)
	}
	if err != nil {
		panelError(w, err)
		return
	}
	panelJSON(w, result)
}

func (p *servicePanel) registrySelection(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "POST required", 405)
		return
	}
	var edit registrySelectionEdit
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	if err := decoder.Decode(&edit); err != nil || decoder.Decode(new(any)) != io.EOF || !edit.valid() {
		http.Error(w, "invalid selection policy edit", 400)
		return
	}
	call := panelCall
	if edit.Edit == "read" || edit.Edit == "effective" {
		// A read ends with the window.
		call = panelRead
	}
	ctx, cancel := call(r)
	ctx, cancel = panelStep(ctx, cancel)
	defer cancel()
	operator, err := panelMachine().ResolveInferenceSelectionOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		panelError(w, err)
		return
	}
	result := registrySelectionResult{}
	scope := "program"
	if edit.AccountDefault {
		scope = "account default"
	}
	switch edit.Edit {
	case "read":
		p.logAction(ctx, "registry.selection.read", map[string]string{"selection.scope": scope, "selection.target_program": edit.TargetProgram, "selection.name": edit.Name})
		var read iwire.SelectionReadV2
		if edit.AccountDefault {
			read, err = operator.WithContext(ctx).ReadAccountDefault(edit.Name)
		} else {
			read, err = operator.WithContext(ctx).Read(edit.TargetProgram, edit.Name)
		}
		if err != nil {
			panelError(w, err)
			return
		}
		result.Read = string(iwire.EncodeSelectionReadV2(&read))
	case "effective":
		read, err := operator.WithContext(ctx).ReadEffective(edit.Name)
		if err != nil {
			panelError(w, err)
			return
		}
		result.Read = string(iwire.EncodeSelectionReadV2(&read))
	case "put":
		candidates := edit.Candidates
		p.logAction(ctx, "registry.selection.put", map[string]string{"selection.scope": scope, "selection.target_program": edit.TargetProgram, "selection.name": edit.Name, "selection.revision": edit.Revision, "selection.candidates": strconv.Itoa(len(candidates))})
		var change iwire.SelectionChange
		if edit.AccountDefault {
			change, err = operator.WithContext(ctx).PutAccountDefault(edit.Revision, iwire.SelectionPolicyV2{Name: edit.Name, Candidates: candidates})
		} else {
			change, err = operator.WithContext(ctx).Put(edit.TargetProgram, edit.Revision, iwire.SelectionPolicyV2{Name: edit.Name, Candidates: candidates})
		}
		if err != nil {
			panelError(w, err)
			return
		}
		result.Change = string(iwire.EncodeSelectionChange(&change))
	case "delete":
		p.logAction(ctx, "registry.selection.delete", map[string]string{"selection.scope": scope, "selection.target_program": edit.TargetProgram, "selection.name": edit.Name, "selection.revision": edit.Revision})
		var change iwire.SelectionChange
		if edit.AccountDefault {
			change, err = operator.WithContext(ctx).DeleteAccountDefault(edit.Revision, edit.Name)
		} else {
			change, err = operator.WithContext(ctx).DeletePolicy(edit.TargetProgram, edit.Revision, edit.Name)
		}
		if err != nil {
			panelError(w, err)
			return
		}
		result.Change = string(iwire.EncodeSelectionChange(&change))
	}
	panelJSON(w, result)
}

// registryView is GET /registry/view. Without a cursor it reads at once.
// With the cursor a reading returned and wait_ms, it first waits on the
// Registry's own Observe (registry@1) until the declarations change or the
// wait ends: an ended wait answers unchanged, and a change, gap or failed
// wait answers a fresh reading.
func (p *servicePanel) registryView(w http.ResponseWriter, r *http.Request) {
	if r.Method != "GET" {
		http.Error(w, "GET required", 405)
		return
	}
	after, wait := r.URL.Query().Get("cursor"), int64(0)
	if raw := r.URL.Query().Get("wait_ms"); raw != "" {
		var err error
		if wait, err = strconv.ParseInt(raw, 10, 64); err != nil || wait < 0 || wait > 30000 || after == "" {
			http.Error(w, "invalid registry observation", http.StatusBadRequest)
			return
		}
	}
	if len(after) > 8192 || !utf8.ValidString(after) {
		http.Error(w, "invalid registry observation", http.StatusBadRequest)
		return
	}
	machine := panelMachine()
	if after != "" {
		if next, unchanged := registryUnchanged(r.Context(), machine, after, wait); unchanged {
			if r.Context().Err() == nil {
				w.Header().Set("Cache-Control", "no-store")
				panelJSON(w, registryWaitEnded{Cursor: next, Unchanged: true})
			}
			return
		}
		if r.Context().Err() != nil {
			return
		}
	}
	ctx, cancel := panelCall(r)
	defer cancel()
	// The cursors come first, so a change during the reading wakes the
	// page's next wait.
	cursors := followActivity(ctx, registrySources(machine), nil, 0)
	// A part that fails keeps the unavailable outcome beside its error, so
	// the reading still encodes and the other parts stay readable.
	view := registryView{Hosts: iclient.HostList{Outcome: iwire.ListOutcomeUnavailable, Hosts: []iclient.HostState{}},
		Providers: fwire.DeclarationList{Outcome: fwire.DeclarationListOutcomeUnavailable, Declarations: []fwire.DeclarationState{}},
		Remote:    []rclient.HostState{}, Titles: map[string]string{}, EnginePackages: make(map[string][]rclient.Engine)}
	if operator, err := machine.ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal}); err != nil {
		view.HostsError = err.Error()
	} else if hosts, err := operator.WithContext(ctx).Hosts(); err != nil {
		view.HostsError = err.Error()
	} else {
		view.Hosts = hosts
	}
	view.Cursor = cursors.After
	registry, err := machine.ResolveRegistry(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		view.ProviderError = err.Error()
	} else if declarations, err := registry.WithContext(ctx).Declarations(); err != nil {
		view.ProviderError = err.Error()
	} else {
		view.Providers = declarations
		for _, state := range withStandings(declarations.Declarations, readProviderStandings(ctx, machine)) {
			title, _ := providerDisplay(state.Declaration.Name, shippedProvider(state))
			if reservedTitle(title) {
				title, _ = providerDisplay(state.Declaration.Name, false)
			}
			view.Titles[state.Declaration.Name] = title
			if state.Role == fwire.DeclarationRoleRemote {
				view.Paired = true
			}
		}
	}
	if routes, err := machine.ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal}); err != nil {
		view.RemoteError = err.Error()
	} else if snapshot, err := routes.WithContext(ctx).Hosts(false); err != nil {
		view.RemoteError = err.Error()
	} else {
		for _, h := range snapshot.Hosts {
			if h.Domain != "" && h.Domain != h.Host {
				view.Remote = append(view.Remote, h)
			}
			if h.Wire == router.WireNative && !h.Hosted && h.Domain == "" && len(h.Engines) > 0 {
				view.EnginePackages[h.Host] = h.Engines
			}
		}
	}
	panelJSON(w, view)
}

// registrySources are the Registry page's waits: registry@1 Observe for
// Services, router@1 ObserveHosts for other PCs' providers (ROUTE-D17), and
// inference operator@1 ObserveOperator for the model server, gateway,
// standard port and key sections (INF-P6). Tests replace it.
var registrySources = func(machine *facade.Machine) []activitySource {
	declarations := activitySource{name: "registry", sections: []string{"providers"}}
	declarations.observe = func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		call, cancel := activityWaitContext(ctx, wait)
		defer cancel()
		registry, err := machine.ResolveRegistry(call, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			if ctx.Err() != nil {
				return activityAnswer{next: cursor}
			}
			return activityFailed
		}
		observation, err := registry.WithContext(call).Observe(cursor, wait.Milliseconds())
		switch {
		case ctx.Err() != nil:
			return activityAnswer{next: cursor}
		case err != nil:
			return activityFailed
		case observation.Outcome != fwire.DeclarationListOutcomePage:
			return activityRefusal(observation.Outcome.String())
		case cursor == "" || observation.Cursor != cursor:
			return activityAnswer{next: observation.Cursor, changed: declarations.sections}
		}
		return activityAnswer{next: cursor}
	}
	hosts := signalActivitySource("hosts", []string{"remote"}, func(ctx context.Context, after string, waitMS int64) (string, string, error) {
		router, err := machine.ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return "", "", err
		}
		o, err := router.WithContext(ctx).ObserveHosts(after, waitMS)
		return o.Outcome.String(), o.Next, err
	})
	hosts = shownActivitySource(hosts, func(ctx context.Context) (any, error) {
		router, err := machine.ResolveRouter(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return nil, err
		}
		snapshot, err := router.WithContext(ctx).Hosts(false)
		return [2]any{snapshot.Hosts, snapshot.Doubled}, err
	})
	operator := shownActivitySource(inferenceOperatorSource("operator", []string{"servers"}), func(ctx context.Context) (any, error) {
		operator, err := machine.ResolveInferenceOperator(ctx, facade.Requirements{Scope: facade.ScopeLocal})
		if err != nil {
			return nil, err
		}
		hosts, err := operator.WithContext(ctx).Hosts()
		if err != nil {
			return nil, err
		}
		keys, err := operator.WithContext(ctx).Keys()
		if err != nil {
			return nil, err
		}
		gateway, err := operator.WithContext(ctx).Gateway()
		if err != nil {
			return nil, err
		}
		port, err := readStandardPort(ctx, operator)
		return [4]any{hosts, keys, gateway, port}, err
	})
	return []activitySource{declarations, hosts, operator}
}

// shownActivitySource narrows s to what the Registry page shows. router@1
// ObserveHosts also wakes on routing decisions and inference operator@1
// ObserveOperator on request records; the page shows neither. On each change
// s reports, shown reads the page's part again, and the change counts only
// when that reading differs from the one the cursor carries. The cursor is
// the reading's digest, a dot, and s's own cursor.
func shownActivitySource(s activitySource, shown func(ctx context.Context) (any, error)) activitySource {
	inner := s.observe
	digest := func(ctx context.Context) string {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		value, err := shown(call)
		if err != nil {
			return ""
		}
		body, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		sum := sha256.Sum256(body)
		return hex.EncodeToString(sum[:])
	}
	s.observe = func(ctx context.Context, cursor string, wait time.Duration) activityAnswer {
		envelope, ok := registryActivityCursor.Parse(cursor)
		if !ok {
			envelope = watchcursor.Envelope{Epoch: cursor}
		}
		seen, after := envelope.Epoch, envelope.Payload
		deadline := time.Now().Add(wait)
		for {
			a := inner(ctx, after, wait)
			if a.off {
				return a
			}
			if len(a.changed) == 0 {
				return activityAnswer{next: registryActivityCursor.Encode(watchcursor.Envelope{Epoch: seen, Payload: a.next})}
			}
			now := digest(ctx)
			if cursor == "" || now == "" || now != seen {
				return activityAnswer{next: registryActivityCursor.Encode(watchcursor.Envelope{Epoch: now, Payload: a.next}), changed: a.changed}
			}
			// Only what the page does not show changed: wait on.
			after, wait = a.next, time.Until(deadline)
			if wait <= 0 || ctx.Err() != nil {
				return activityAnswer{next: seen + "." + after}
			}
		}
	}
	return s
}

// registryUnchanged waits at most wait milliseconds on the page's waits
// after the cursors in after. It reports true, with the cursor to wait on
// next, only for a wait in which nothing changed; a change, a refusal or a
// cursor that does not decode is read afresh by the caller.
func registryUnchanged(ctx context.Context, machine *facade.Machine, after string, wait int64) (string, bool) {
	cursors := decodeActivityToken(after)
	if cursors == nil {
		return "", false
	}
	reply := followActivity(ctx, registrySources(machine), cursors, time.Duration(wait)*time.Millisecond)
	return reply.After, len(reply.Sections) == 0 && ctx.Err() == nil
}

// registryActivityCursor is the page digest and the inner activity cursor.
var registryActivityCursor = watchcursor.Codec{Separator: "."}
