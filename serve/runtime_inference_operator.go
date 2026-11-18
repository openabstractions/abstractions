package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	cas "github.com/openabstractions/abstraction-cas/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	routerwire "github.com/openabstractions/abstraction-router/go/abstraction/router"
	"github.com/openabstractions/abstraction-router/go/hostedcatalogue"
	watch "github.com/openabstractions/abstraction-watch/go"
)

// Files the inference operator keeps beside hosts.json in <state>/inference.
const (
	inferenceJournalFile = "audit.jsonl"
	inferenceKeysFile    = "keys.json"
	// localKeyPrefix begins every local key; the name tag follows it.
	localKeyPrefix = "oalk_"
	// hostAddWhy is the provenance of the rules AddHost writes.
	hostAddWhy          = "inference server add"
	credentialStoreWhy  = "credential stored for declared inference server"
	hostedApplyStartWhy = "hosted inference apply rule at runtime start"
	// declaredByOperator is the declared_by of a host added through operator@1.
	declaredByOperator = "operator"
)

// defaultProfiles is what a host serves when its entry names no profiles:
// router.DefaultProfiles owns the capability table. Local kinds use the ordinary
// OpenAI-compatible default; catalogue membership alone advertises no capability.
func defaultProfiles(hosted bool, wire string) []string {
	if !hosted {
		wire = router.WireOpenAICompatible
	}
	return router.DefaultProfiles(router.NewHosted("", "", wire, ""))
}

// entryProfiles is what a host serves: the profiles it declares, else its
// wire's. A hosted server at a preset's address serves only the profiles the
// preset declares (DeepSeek serves chat), whatever an earlier registration
// wrote.
func entryProfiles(hosted bool, kind, base string, declared []string) []string {
	profiles := declared
	if len(profiles) == 0 {
		profiles = defaultProfiles(hosted, kind)
	}
	if !hosted {
		return profiles
	}
	preset, ok := hostedcatalogue.PresetFor(base, kind)
	if !ok || len(preset.Profiles) == 0 {
		return profiles
	}
	var kept []string
	for _, p := range profiles {
		if slices.Contains(preset.Profiles, p) {
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return slices.Clone(preset.Profiles)
	}
	return kept
}

func validProfiles(profiles []string) bool {
	if len(profiles) > 16 {
		return false
	}
	seen := map[string]bool{}
	for _, p := range profiles {
		if seen[p] || !router.ValidModality(p) {
			return false
		}
		seen[p] = true
	}
	return true
}

func ceilingOf(c *iwire.CeilingLimit) inference.Ceiling {
	return inference.Ceiling{TokensPerDay: c.TokensPerDay, MicrosPerDay: c.MicrosPerDay, RequestsPerDay: c.RequestsPerDay,
		ImagesPerDay: c.ImagesPerDay, AudioSecondsPerDay: c.AudioSecondsPerDay, CharactersPerDay: c.CharactersPerDay}
}

func ceilingLimit(c inference.Ceiling) *iwire.CeilingLimit {
	return &iwire.CeilingLimit{TokensPerDay: c.TokensPerDay, MicrosPerDay: c.MicrosPerDay, RequestsPerDay: c.RequestsPerDay,
		ImagesPerDay: c.ImagesPerDay, AudioSecondsPerDay: c.AudioSecondsPerDay, CharactersPerDay: c.CharactersPerDay}
}

// keyRecord is one local key's metadata in keys.json. The key itself lives
// only in the platform store, as a holder record of kind local-key@1.
type keyRecord struct {
	Program      string `json:"program"`
	Name         string `json:"name"`
	Credential   string `json:"credential,omitempty"`
	IssuedUnixMS int64  `json:"issued_unix_ms"`
	IssuedBy     string `json:"issued_by"`
}

type keyIndex struct {
	Version int         `json:"version"`
	Keys    []keyRecord `json:"keys"`
}

func (k *keyIndex) byName(name string) (keyRecord, bool) {
	for _, r := range k.Keys {
		if r.Name == name {
			return r, true
		}
	}
	return keyRecord{}, false
}

var (
	inferenceHostName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	ownedWireKind     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}/[a-z0-9][a-z0-9_.-]{0,62}@[1-9][0-9]{0,5}$`)
	localKeyShape     = regexp.MustCompile(`^oalk_([0-9a-f]{16})([0-9a-f]{8})_[A-Za-z0-9_-]{43}$`)
	// hostedWireKinds is every router.thrift wire_kinds member a hosted host
	// may declare, excluding oa-remote@1: a remote runtime is its own
	// declaration role, validated by validProviderDeclaration's d.remote()
	// branch, never by validEntry. router.thrift FAC-R6's HostEntry.profiles
	// doc already names "a wire kind (router wire_kinds or <owner>/<name>@<n>)"
	// as the accepted shape; this was openai-compatible and anthropic-messages
	// only, which left every other wire_kinds member, including
	// openai-realtime, refused here as "invalid host" with no caller-visible
	// reason beyond the runtime's own log.
	hostedWireKinds = func() []string {
		out := make([]string, 0, len(routerwire.WireKinds))
		for _, k := range routerwire.WireKinds {
			if k != router.WireRemote {
				out = append(out, k)
			}
		}
		return out
	}()
)

// localKeyName is the holder record name a presented key names.
func localKeyName(key string) (string, bool) {
	m := localKeyShape.FindStringSubmatch(key)
	if m == nil {
		return "", false
	}
	return "local-key." + m[1] + "." + m[2], true
}

// mintLocalKey makes a key for program: a tag of the program, a random suffix
// that keeps a reissued key's record name distinct from a revoked one's
// tombstone, and 32 random bytes.
func mintLocalKey(program string) (name, key string, err error) {
	// The tag only names the record: the random suffix keeps names apart and
	// no lookup recomputes it, so the program's spelling is hashed as given.
	sum := sha256.Sum256([]byte(program))
	tag := hex.EncodeToString(sum[:8])
	var suffix [4]byte
	var secret [32]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", "", err
	}
	if _, err := rand.Read(secret[:]); err != nil {
		return "", "", err
	}
	s := hex.EncodeToString(suffix[:])
	return "local-key." + tag + "." + s, localKeyPrefix + tag + s + "_" + base64.RawURLEncoding.EncodeToString(secret[:]), nil
}

// inferenceOperator serves abstraction.inference/operator@1 for the runtime:
// the host configuration in hosts.json, the local keys in keys.json and the
// holder, and the audit journal. Every call decides its action on resource
// account for the bound caller through the runtime's rights policy.
type inferenceOperator struct {
	mu          sync.Mutex
	dir         string
	credentials *runtimeCredentials
	router      *router.Router
	ceilings    *inference.Ceilings
	journal     *inference.Journal
	// cardPool is the accelerator memory the resource table counts for the
	// model host's card; nil or zero when unknown.
	cardPool func() int64
	// keys is written under mu and keysMu both, and read under either.
	// verifyKey reads it under keysMu alone: a key revoke holds mu while the
	// gateway window checks its sessions again, and each check verifies its
	// key (INF-W8). keysMu is never held across a holder call.
	keysMu sync.Mutex
	keys   keyIndex
	report func(error)
	// gateway is the window control SetGateway applies; assigned at composition.
	gateway *gatewayControl
	// standardPort is the standard-port control SetOllama applies; assigned at
	// composition.
	standardPort *standardPortControl
	// providers holds the provider declarations (provider.go); nil when they
	// could not be opened.
	providers *runtimeProviders
	// observed is the gate ObserveOperator waits on (runtime_inference_observe.go).
	observeOnce sync.Once
	observed    *watch.Gate
}

func newInferenceOperator(dir string, c *runtimeCredentials, r *router.Router, ceilings *inference.Ceilings, journal *inference.Journal, report func(error)) (*inferenceOperator, error) {
	o := &inferenceOperator{dir: dir, credentials: c, router: r, ceilings: ceilings, journal: journal, report: report, keys: keyIndex{Version: 1}}
	raw, err := os.ReadFile(filepath.Join(dir, inferenceKeysFile))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &o.keys); err != nil || o.keys.Version != 1 {
			return nil, fmt.Errorf("inference: %s is not a version 1 key index", inferenceKeysFile)
		}
	}
	o.followOperatorChanges()
	return o, nil
}

// gate decides action on account for caller: "" when permitted, else the
// operator outcome word, and logs why it refused.
func (o *inferenceOperator) gate(ctx context.Context, caller inference.Subject, action string) string {
	word, cause := o.admits(ctx, caller, action)
	if word != "" && o.report != nil {
		o.report(fmt.Errorf("inference: operator %s %s for account %q program %q: %s", action, word, caller.Account, caller.Program, cause))
	}
	return word
}

// admits is gate without the log line, for a read that lists what caller
// may see: the word, and the missing expectation when the word is not "".
func (o *inferenceOperator) admits(ctx context.Context, caller inference.Subject, action string) (word, cause string) {
	switch {
	case caller.Account == "":
		return "forbidden", "the caller's account is unproven"
	case caller.Program == "":
		return "forbidden", "the caller's program is unproven"
	case caller.Account != o.credentials.owner:
		return "forbidden", "the caller's account is not this runtime's account " + o.credentials.owner
	}
	// A box is never an actor: it holds selection.manage on its own policies
	// alone, and every operator action here (hosts, keys, audit, the gateway,
	// budgets, other programs' and the account's selections, provider
	// declarations) refuses it whatever its rules name.
	if identity.ValidOneBoxSubject(caller.Program) && action != inference.ActionSelectionManage {
		return "forbidden", "a box is no operator"
	}
	decision := o.credentials.runtimeRights.decide(ctx, rwire.Subject{Account: caller.Account, Program: caller.Program}, action, credentials.ResourceAccount)
	if decision.Outcome == rwire.DecisionOutcomePermitted {
		return "", ""
	}
	cause = "the rights decision on " + credentials.ResourceAccount + " is " + decision.Outcome.String()
	if enforce.Evaluated(decision.Outcome) {
		return "forbidden", cause
	}
	return "unavailable", cause
}

func writeAtomically(path string, value any) error {
	return cas.Change(path, func([]byte) ([]byte, error) {
		raw, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return nil, err
		}
		return append(raw, '\n'), nil
	})
}

// readConfig reads hosts.json and its revision, the digest of its bytes.
func (o *inferenceOperator) readConfig() (inferenceHosts, string, error) {
	raw, err := os.ReadFile(filepath.Join(o.dir, inferenceHostsFile))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return inferenceHosts{}, "", err
	}
	sum := sha256.Sum256(raw)
	revision := "hosts-v1:" + hex.EncodeToString(sum[:12])
	var config inferenceHosts
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &config); err != nil {
			return config, revision, err
		}
	}
	return config, revision, nil
}

// hostFiles is every host declaration the registry holds, in name order.
func (o *inferenceOperator) hostFiles() []providerFile {
	return o.hostFilesContext(context.Background())
}

func (o *inferenceOperator) hostFilesContext(ctx context.Context) []providerFile {
	if o.providers == nil {
		return nil
	}
	return o.providers.hostFilesObserved(ctx, nil)
}

func loopbackName(host string) bool {
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// localKindRouted reports whether the router builds a host of kind.
func localKindRouted(kind string) bool {
	_, err := router.NewLocal(kind, "http://127.0.0.1:1")
	return err == nil
}

// validEntry returns the invalid field of an AddHost entry, or "".
func validEntry(e iwire.HostEntry) string {
	if !inferenceHostName.MatchString(e.Name) {
		return "name"
	}
	if e.DeclaredBy != "" {
		return "declared_by"
	}
	if !validProfiles(e.Profiles) {
		return "profiles"
	}
	u, err := url.Parse(e.Base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && loopbackName(u.Hostname()))) {
		return "base"
	}
	if !e.Hosted {
		switch {
		case !inferenceHostName.MatchString(e.Kind):
			// Any kind name reads; AddHost builds only a kind the router
			// routes (localKindRouted), from the host-kinds catalogue.
			return "kind"
		case e.Name != e.Kind:
			return "name"
		case e.Credential != "" || e.Ceiling != nil:
			return "credential"
		}
		return ""
	}
	if !slices.Contains(hostedWireKinds, e.Kind) && !ownedWireKind.MatchString(e.Kind) {
		return "kind"
	}
	if e.Credential != "" && !credentials.ValidName(e.Credential) {
		return "credential"
	}
	if c := e.Ceiling; c != nil && (ceilingOf(c).Negative() || e.Credential == "") {
		return "ceiling"
	}
	return ""
}

// refreshHosts gives the router the declarations again, after one changed.
func (o *inferenceOperator) refreshHosts(ctx context.Context) error {
	return o.refreshHostsContext(ctx, true, "provider change")
}

type startupHostSurveyKey struct{}

type startupHostSurveyScope struct {
	lifetime   context.Context
	finished   atomic.Bool
	flightOnce sync.Once
	flight     struct{ context.Context }
}

// Only the checked observation's lifetime and private scope cross into the
// Router flight. The caller's other values stay with that caller.
type startupSurveyLifetime struct {
	context.Context
	scope *startupHostSurveyScope
}

func (l startupSurveyLifetime) Value(key any) any {
	if _, ok := key.(startupHostSurveyKey); ok {
		return l.scope
	}
	return nil
}

func startupHostSurveyFrom(ctx context.Context) *startupHostSurveyScope {
	scope, _ := ctx.Value(startupHostSurveyKey{}).(*startupHostSurveyScope)
	return scope
}

// The router shares surveys. Join the startup lifetime at the actual callback
// even when the shared survey created its own context.
func (s *startupHostSurveyScope) bind(ctx context.Context) (context.Context, func()) {
	if s == nil || s.finished.Load() {
		return ctx, func() {}
	}
	ctx = context.WithValue(ctx, startupHostSurveyKey{}, s)
	var cancel context.CancelFunc
	if deadline, ok := s.lifetime.Deadline(); ok {
		ctx, cancel = context.WithDeadline(ctx, deadline)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	stop := context.AfterFunc(s.lifetime, cancel)
	if s.lifetime.Err() != nil {
		cancel()
	}
	return ctx, func() { stop(); cancel() }
}

func hostSurveyRegistryContext(ctx context.Context) context.Context {
	if startupHostSurveyFrom(ctx) != nil {
		return ctx
	}
	return context.Background()
}

func (o *inferenceOperator) refreshHostsContext(ctx context.Context, survey bool, reason ...string) error {
	if o.providers != nil {
		o.providers.hostRefreshes.Add(1)
	}
	why := "provider change"
	if len(reason) > 0 && reason[0] != "" {
		why = reason[0]
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if ctx.Done() != nil {
		scope := &startupHostSurveyScope{lifetime: ctx}
		ctx = context.WithValue(ctx, startupHostSurveyKey{}, scope)
		defer func() {
			if ctx.Err() == nil {
				scope.finished.Store(true)
				if o.providers != nil {
					o.providers.startupEngineSurvey.CompareAndSwap(scope, nil)
				}
			}
		}()
	}
	var finish func()
	for {
		// An edit that meets the startup adoption waits for it to publish.
		var changed <-chan struct{}
		if o.providers != nil && o.providers.hostBindings != nil {
			changed = o.providers.hostBindings.stateChanged()
		}
		o.mu.Lock()
		if err := ctx.Err(); err != nil {
			o.mu.Unlock()
			return err
		}
		finish = o.providers.beginHostBindingEdit(ctx, why)
		if finish != nil {
			break
		}
		o.mu.Unlock()
		if changed == nil {
			return errHostAdoptionActive
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return fmt.Errorf("%w: %w", errHostAdoptionActive, ctx.Err())
		}
	}
	var bindings *runtimeHostBindings
	if o.providers != nil {
		bindings = o.providers.hostBindings
	}
	if bindings != nil {
		// An incomplete route read cannot publish a new binding view.
		bindings.routerFailed.Store(true)
	}
	release := func() {
		o.mu.Unlock()
		finish()
	}
	var budgetStamp, routeStamp hostSourceStamp
	var budgetEvidence, evidence providerReadEvidence
	if bindings != nil {
		budgetEvidence.stamp = &budgetStamp
		evidence.stamp = &routeStamp
	}
	var files []providerFile
	if o.providers != nil {
		files = o.providers.hostFilesObserved(ctx, &budgetEvidence)
		if bindings != nil && !budgetEvidence.incomplete && ctx.Err() == nil {
			bindings.withdrawChangedHostBindings(files)
		}
	}
	if err := ctx.Err(); err != nil {
		o.providers.failedHostRead(err)
		release()
		return err
	}
	if budgetEvidence.incomplete {
		o.providers.failedHostRead(nil)
		release()
		return errors.New("host permissions: incomplete Registry budget input")
	}
	if err := o.ceilings.ReplaceLimits(declarationBudgets(files)); err != nil {
		o.providers.invalidateHostBindings()
		release()
		o.report(err)
		return err
	}
	hosts, err := routerHostsObservedContext(ctx, o.providers, &evidence)
	if cause := ctx.Err(); cause != nil {
		o.providers.failedHostRead(cause)
		release()
		return cause
	}
	// No binding can answer from the previous route after SetHosts. Settle
	// the new publication with its own registry read after releasing o.mu.
	// Paired hosts are a separate listing. Their failed read withdraws only
	// the peers, and the local hosts publish their bindings.
	complete := (err == nil || errors.Is(err, errPairedDiscovery) || errors.Is(err, errAmbiguousHost)) && !evidence.incomplete
	// Paired discovery follows the local reads and has its own authority.
	// The final binding publication independently proves the current registry.
	if complete && bindings != nil && !maps.Equal(budgetStamp, routeStamp) {
		err = errHostSourceChanged
		complete = false
	}
	if !complete {
		o.providers.failedHostRead(err)
		release()
		if err != nil {
			return err
		}
		return errors.New("host permissions: incomplete Registry route input")
	}
	o.router.SetHosts(hosts...)
	if bindings != nil && complete {
		bindings.routerFailed.Store(false)
	}
	release()
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	// Readers of the last snapshot must stop seeing withdrawn hosts even
	// after an incomplete refresh. The operator owns that survey.
	if survey {
		o.surveyHosts(ctx)
	}
	if err != nil {
		o.report(err)
		return err
	}
	if evidence.incomplete {
		return errors.New("host permissions: incomplete Registry route input")
	}
	return nil
}

func (o *inferenceOperator) surveyHosts(ctx context.Context) {
	_ = o.router.SurveyContext(ownedHostSurveyContext(ctx, o.router))
}

func ownedHostSurveyContext(ctx context.Context, routes *router.Router) context.Context {
	if scope := startupHostSurveyFrom(ctx); scope != nil {
		scope.flightOnce.Do(func() {
			scope.flight.Context = startupSurveyLifetime{Context: scope.lifetime, scope: scope}
		})
		return context.WithValue(ctx, routes, &scope.flight)
	}
	return context.WithValue(ctx, routes, routes)
}

// hostRevision is the revision host edits take, the registry's revision.
func (o *inferenceOperator) hostRevision() (string, error) {
	if o.providers == nil {
		return "", errors.New("inference: the runtime holds no declarations")
	}
	o.providers.mu.Lock()
	defer o.providers.mu.Unlock()
	_, revision, err := o.providers.read()
	return revision, err
}

func (o *inferenceOperator) Hosts(ctx context.Context, caller inference.Subject) iwire.HostList {
	refused := func(outcome iwire.ListOutcome) iwire.HostList {
		return iwire.HostList{Outcome: outcome, Hosts: []iwire.HostState{}}
	}
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return refused(inferenceListRefusal(word))
	}
	return o.hostList(ctx, true)
}

// hostList serves an admitted request or projects the committed observation.
func (o *inferenceOperator) hostList(ctx context.Context, read bool) iwire.HostList {
	refused := func(outcome iwire.ListOutcome) iwire.HostList {
		return iwire.HostList{Outcome: outcome, Hosts: []iwire.HostState{}}
	}
	o.mu.Lock()
	_, _, err := o.readConfig()
	revision, revisionErr := o.hostRevision()
	o.mu.Unlock()
	if err != nil || revisionErr != nil {
		if read {
			o.report(errors.Join(err, revisionErr))
		}
		return refused(iwire.ListOutcomeUnavailable)
	}
	var states []router.HostState
	if read {
		states, _, _, _, _, err = o.router.ResidencyContext(ctx, false)
		if err != nil {
			return refused(iwire.ListOutcomeUnavailable)
		}
	} else {
		states, _, _, _, _ = o.router.CommittedResidency()
	}
	byName := map[string]router.HostState{}
	for _, s := range states {
		byName[s.Host] = s
	}
	list := iwire.HostList{Outcome: iwire.ListOutcomePage, Revision: revision, Hosts: []iwire.HostState{}}
	_, pairedErr := o.providers.readPairedHosts()
	for _, f := range o.hostFiles() {
		if f.Disabled {
			continue
		}
		entry := f.hostEntry()
		s, surveyed := byName[entry.Name]
		state := iwire.HostState{Entry: entry, Up: s.Up, Why: hostedDownReason(s.Why, entry.Credential, o.credentials.operators[0])}
		if !surveyed {
			state.Why = "not surveyed yet"
		}
		if pairedErr != nil && pairedErr.Outcome == pairedReadClash && pairedErr.Name == entry.Name {
			state.Up, state.Why = false, pairedNameClashReason
		}
		if entry.Credential != "" {
			day, tokens, micros, requests, images, audioSeconds, characters := o.ceilings.SpendUnits(entry.Credential)
			state.Spend = &iwire.Spend{Day: day, Tokens: tokens, Micros: micros, Requests: requests, Images: images, AudioSeconds: audioSeconds, Characters: characters}
		}
		list.Hosts = append(list.Hosts, state)
	}
	return list
}

func (o *inferenceOperator) AddHost(ctx context.Context, caller inference.Subject, expected string, entry iwire.HostEntry) iwire.HostChange {
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return iwire.HostChange{Outcome: inferenceEditRefusal(word)}
	}
	if field := validEntry(entry); field != "" {
		return iwire.HostChange{Outcome: iwire.EditOutcomeInvalid, Reason: field}
	}
	// A new local host needs a kind the router routes. Kept declarations of
	// such a kind stay readable, so validEntry still accepts it.
	if !entry.Hosted && !localKindRouted(entry.Kind) {
		return iwire.HostChange{Outcome: iwire.EditOutcomeInvalid, Reason: "kind"}
	}
	if o.providers == nil {
		return iwire.HostChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	entry.Profiles = entryProfiles(entry.Hosted, entry.Kind, entry.Base, entry.Profiles)
	// The host and the exact rules it writes (hostRuleList), its credential
	// apply rule included, apply together: at once for the Panel window and an
	// exempt elevated caller, and otherwise only on the person's Allow of one
	// typed request (architect ruling (3) of 2026-11-22, RIGHTS-O17). A host
	// add names no program, so it has no product standing.
	by := rwire.Subject{Account: caller.Account, Program: caller.Program}
	rules := o.hostRuleList(caller, entry)
	// The person reads where the server is, not only its name.
	request := rwire.PolicyChange{Kind: rwire.ChangeKindDeclaration, Name: entry.Name, Address: entry.Base, Rules: o.policyRules(rules)}
	changes := o.changes()
	route, pending, deliberate := changes.declarationRoute(ctx, boundPeer(ctx, by), by, false)
	declaredBy := hostAddDeclarer(changes != nil, deliberate, caller.Program)
	apply := func(ctx context.Context, expected string, deliberate bool) iwire.HostChange {
		// A host is a registry declaration of role host: the registry decides
		// the revision, the name and the count, and its watchers give the
		// router the new host. The registry's own lock is taken without o.mu.
		applied, binding := o.providers.declareAdmitted(ctx, expected, newHostFile(entry, declaredBy), o.providerEditAdmission(ctx, caller, inference.ActionHostManage), false)
		if applied.Outcome != wire.DeclarationEditOutcomeApplied {
			return iwire.HostChange{Outcome: hostEditOf(applied.Outcome), Revision: applied.Revision, Reason: applied.Reason}
		}
		change := iwire.HostChange{Outcome: iwire.EditOutcomeApplied, Revision: applied.Revision}
		if err := o.writeDeclaredRules(ctx, rules, deliberate, binding); err != nil {
			o.report(err)
			change.Reason = "rules:" + err.Error()
		}
		// The declaration watcher may have surveyed before this call could
		// grant the runtime's credential access. Publish a final post-rule
		// observation so a newly added hosted server can expose its current
		// models immediately.
		if err := o.refreshHosts(ctx); err != nil {
			change.Reason = "hosts:unavailable"
		}
		return change
	}
	if pending {
		state := changes.requestDeclaration(ctx, by, changes.requesterOf(boundPeer(ctx, by), by), request, nil, func(ctx context.Context) bool {
			_, current, err := o.providers.listPinned()
			return err == nil && apply(ctx, current, true).Outcome == iwire.EditOutcomeApplied
		})
		if state.ID == "" {
			return iwire.HostChange{Outcome: inferenceEditRefusal(state.Outcome.String())}
		}
		return iwire.HostChange{Outcome: iwire.EditOutcomeForbidden, Reason: pendingReason(state)}
	}
	var change iwire.HostChange
	changes.applyDeclaration(by, request, route, func() bool {
		change = apply(ctx, expected, deliberate)
		return change.Outcome == iwire.EditOutcomeApplied
	})
	return change
}

// hostAddDeclarer is the declared_by a host add records. The person's word
// "operator" belongs to the Panel window, an exempt elevated caller, and a
// runtime with no rights gate; any other caller is recorded by its program,
// or as "app" when it has none.
func hostAddDeclarer(gated, deliberate bool, program string) string {
	switch {
	case !gated || deliberate:
		return declaredByOperator
	case program == "":
		return "app"
	}
	return program
}

// changes is the runtime's rights change gate, or nil without one.
func (o *inferenceOperator) changes() *rightsChanges {
	if o == nil || o.credentials == nil || o.credentials.runtimeRights == nil {
		return nil
	}
	return o.credentials.runtimeRights.changes
}

// hostEditOf is the host edit outcome of a registry edit outcome.
func hostEditOf(outcome wire.DeclarationEditOutcome) iwire.EditOutcome {
	switch outcome {
	case wire.DeclarationEditOutcomeApplied:
		return iwire.EditOutcomeApplied
	case wire.DeclarationEditOutcomeConflict:
		return iwire.EditOutcomeConflict
	case wire.DeclarationEditOutcomeUnknown:
		return iwire.EditOutcomeUnknown
	case wire.DeclarationEditOutcomeInvalid:
		return iwire.EditOutcomeInvalid
	case wire.DeclarationEditOutcomeForbidden:
		return iwire.EditOutcomeForbidden
	}
	return iwire.EditOutcomeUnavailable
}

// ensureHostedApplyRule gives the runtime's own operator program the
// abstraction.credentials/apply rule its own survey of a hosted host needs,
// unless a rule on that target already exists: composeInference's
// UseCredentials applies every hosted host's credential as the runtime's own
// program, never the caller's, so this is the one rule that program needs to
// survey the host at all. AddHost writes the rule when it declares
// the host after its credential is registered; credentialStored handles the
// reverse order at the explicit Store edit. A remote runtime applies
// its own credential; this runtime needs no apply rule for it.
func (o *inferenceOperator) ensureHostedApplyRule(ctx context.Context, by rwire.Subject, entry iwire.HostEntry, why string) error {
	if !entry.Hosted || entry.Credential == "" || entry.Kind == router.WireRemote {
		return nil
	}
	r := o.credentials.runtimeRights
	rules := r.permissionRules(o.credentials.operators[0], []installationRule{{credentials.ActionApply, credentials.ResourceFor(entry.Credential)}})
	return r.ensureAutomaticPermissions(ctx, rules, rights.RuleEdit{By: by, Why: why})
}

// credentialStored joins a newly stored credential to existing declarations.
// Listing remains observational, and existing deny rules remain authoritative.
func (o *inferenceOperator) credentialStored(ctx context.Context, caller cwire.Subject, name string) error {
	var errs []error
	var reread []string
	for _, f := range o.hostFiles() {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if f.Disabled || f.Declaration.Host.Credential != name {
			continue
		}
		entry := f.hostEntry()
		err := o.ensureHostedApplyRule(ctx, rwire.Subject{Account: caller.Account, Program: caller.Program}, entry, credentialStoreWhy)
		errs = append(errs, err)
		if err == nil {
			reread = append(reread, entry.Name)
		}
	}
	// A stored credential is a host change: the listings it unlocks are read
	// now, and a survey that read them before it records nothing (router
	// CONTRACT.md ROUTE-D12). When the store's call ends first, the survey is
	// cancelled and the clock reads the forgotten hosts at its next tick.
	if len(reread) > 0 && o.router != nil {
		if err := o.router.RereadHosts(ctx, reread...); err != nil && ctx.Err() == nil && o.report != nil {
			o.report(fmt.Errorf("inference: reading hosts for stored credential %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// hostedDownReason turns the router's own credential:<outcome>:<name> down
// reason into one naming the subject the missing rule is actually for: a
// hosted host's survey always applies its credential as runtimeProgram, the
// runtime's own operator program, never the program asking for this list, so
// a credential refusal here is always about that program's own rule.
func hostedDownReason(why, credentialName, runtimeProgram string) string {
	if credentialName == "" {
		return why
	}
	const prefix = "credential:"
	suffix := ":" + credentialName
	if !strings.HasPrefix(why, prefix) || !strings.HasSuffix(why, suffix) {
		return why
	}
	outcome := strings.TrimSuffix(strings.TrimPrefix(why, prefix), suffix)
	return fmt.Sprintf("credential:%s for %s", outcome, runtimeProgram)
}

func (o *inferenceOperator) permitProviderRules(by rwire.Subject, program string, rules []installationRule) []error {
	r := o.credentials.runtimeRights
	err := r.ensureAutomaticPermissions(context.Background(), r.permissionRules(program, rules), rights.RuleEdit{By: by, Why: providerAddWhy})
	if err != nil {
		return []error{err}
	}
	return nil
}

// permitCardRules is the one writer of a card holder's rules (facade
// CONTRACT.md FAC-R3): hold on each card the program's declaration names
// and, with any card, hold on awake, since a card holder runs GPU work and
// holds the wake lease while it does (resource CONTRACT.md RES-G5, RES-A1).
// A provider's Declare and the runtime's sweep of declarations both write
// through it. An existing rule, a deny included, stays as it is.
func (o *inferenceOperator) permitCardRules(by rwire.Subject, program string, cards []string) []error {
	var rules []installationRule
	for _, card := range cards {
		rules = append(rules, installationRule{resourceservice.ActionHold, ResourceCard(card)})
	}
	if len(cards) > 0 {
		rules = append(rules, installationRule{resourceservice.ActionHold, resourceservice.ResourceAwake})
	}
	return o.permitProviderRules(by, program, rules)
}

// permitMemoryRules is the one writer of a loan@1 lender's hold rules:
// abstraction.resource/hold on each resource it counts lent sections in
// (KIT-MR15). An existing rule, a deny included, stays as it is.
func (o *inferenceOperator) permitMemoryRules(by rwire.Subject, program string, resources []string) []error {
	var rules []installationRule
	for _, resource := range resources {
		rules = append(rules, installationRule{resourceservice.ActionHold, resource})
	}
	return o.permitProviderRules(by, program, rules)
}

// permitStoreRules is the one writer of an inventory source's acceptance
// rules: abstraction.storage/inventory.provide on store:<name> for each store
// the program's declaration names (content.thrift InventorySource). A
// provider's Declare and the runtime's sweep of declarations both write
// through it, so an installation's declaration, which never passes through
// Declare, has its stores accepted too (VISION 2026-09-22: the installation
// declares the provider and its rules are written for the bundled program).
// An existing rule, a deny included, stays as it is.
func (o *inferenceOperator) permitStoreRules(by rwire.Subject, program string, stores []string) []error {
	var rules []installationRule
	for _, store := range stores {
		rules = append(rules, installationRule{ActionInventoryProvide, ResourceStore(store)})
	}
	return o.permitProviderRules(by, program, rules)
}

func (o *inferenceOperator) RemoveHost(ctx context.Context, caller inference.Subject, expected, name string) iwire.HostChange {
	if word := o.gate(ctx, caller, inference.ActionHostManage); word != "" {
		return iwire.HostChange{Outcome: inferenceEditRefusal(word)}
	}
	if !inferenceHostName.MatchString(name) {
		return iwire.HostChange{Outcome: iwire.EditOutcomeInvalid, Reason: "name"}
	}
	if o.providers == nil {
		return iwire.HostChange{Outcome: iwire.EditOutcomeUnavailable}
	}
	// Only a host leaves through RemoveHost; a provider or a remote runtime
	// leaves through the registry's own Withdraw. A disabled operator host
	// stays removable, as on the canonical path; a disabled product or
	// installation host is already withdrawn.
	if !slices.ContainsFunc(o.hostFiles(), func(f providerFile) bool {
		return f.Declaration.Name == name && (!f.Disabled || f.Source == declarationSourceOperator)
	}) {
		revision, err := o.hostRevision()
		if err != nil {
			o.report(err)
			return iwire.HostChange{Outcome: iwire.EditOutcomeUnavailable}
		}
		if expected != revision {
			return iwire.HostChange{Outcome: iwire.EditOutcomeConflict, Revision: revision, Reason: "revision"}
		}
		return iwire.HostChange{Outcome: iwire.EditOutcomeUnknown, Revision: revision}
	}
	withdrawn := o.providers.removeAdmitted(ctx, expected, name, o.providerEditAdmission(ctx, caller, inference.ActionHostManage))
	if withdrawn.Outcome != wire.DeclarationEditOutcomeApplied {
		return iwire.HostChange{Outcome: hostEditOf(withdrawn.Outcome), Revision: withdrawn.Revision, Reason: withdrawn.Reason}
	}
	if err := o.refreshHosts(ctx); err != nil {
		o.report(err)
	}
	return iwire.HostChange{Outcome: iwire.EditOutcomeApplied, Revision: withdrawn.Revision, Reason: withdrawn.Reason}
}

// holderRecords lists the runtime account's holder records by name.
func (o *inferenceOperator) holderRecords() (map[string]cwire.Metadata, error) {
	out := map[string]cwire.Metadata{}
	cursor := ""
	for {
		page := o.credentials.holder.List(o.credentials.owner, cursor, 64)
		if page.Outcome != cwire.PageOutcomePage {
			return nil, fmt.Errorf("inference: holder list %s", page.Outcome)
		}
		for _, r := range page.Records {
			out[r.Name] = r
		}
		if page.Complete {
			return out, nil
		}
		cursor = page.Next
	}
}

func keyState(r cwire.Metadata, held bool) iwire.KeyState {
	switch {
	case !held || r.State == cwire.StateRevoked || r.State == cwire.StateExpired:
		return iwire.KeyStateRevoked
	case r.State == cwire.StateLost:
		return iwire.KeyStateLost
	}
	return iwire.KeyStateActive
}

// revokeProgramKeys revokes every active key for one subject identity. Older
// indexes can contain both the long and DOS short spelling of the same file.
func revokeProgramKeys(keys []keyRecord, records map[string]cwire.Metadata, program string,
	revoke func(revision, name string) cwire.RevokeOutcome) iwire.EditOutcome {
	revoked := false
	for _, k := range keys {
		held, ok := records[k.Name]
		if !oasetup.SamePrograms(k.Program, program) || keyState(held, ok) == iwire.KeyStateRevoked {
			continue
		}
		switch revoke(held.Revision, k.Name) {
		case cwire.RevokeOutcomeRevoked:
			revoked = true
		case cwire.RevokeOutcomeUnknown:
			continue
		default:
			return iwire.EditOutcomeUnavailable
		}
	}
	if revoked {
		return iwire.EditOutcomeApplied
	}
	return iwire.EditOutcomeUnknown
}

func (o *inferenceOperator) Keys(ctx context.Context, caller inference.Subject) iwire.KeyList {
	if word := o.gate(ctx, caller, inference.ActionKeyIssue); word != "" {
		return iwire.KeyList{Outcome: inferenceListRefusal(word), Keys: []iwire.LocalKey{}}
	}
	return o.keyList()
}

// keyList is Keys' answer for a permitted caller.
func (o *inferenceOperator) keyList() iwire.KeyList {
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.holderRecords()
	if err != nil {
		o.report(err)
		return iwire.KeyList{Outcome: iwire.ListOutcomeUnavailable, Keys: []iwire.LocalKey{}}
	}
	list := iwire.KeyList{Outcome: iwire.ListOutcomePage, Keys: []iwire.LocalKey{}}
	for _, k := range o.keys.Keys {
		held, ok := records[k.Name]
		list.Keys = append(list.Keys, iwire.LocalKey{Program: k.Program, Name: k.Name, Credential: k.Credential, IssuedUnixMs: k.IssuedUnixMS, IssuedBy: k.IssuedBy, State: keyState(held, ok)})
	}
	return list
}

func (o *inferenceOperator) IssueKey(ctx context.Context, caller inference.Subject, program, credential string) iwire.KeyIssued {
	if word := o.gate(ctx, caller, inference.ActionKeyIssue); word != "" {
		return iwire.KeyIssued{Outcome: inferenceEditRefusal(word)}
	}
	switch {
	case !identity.ValidSubjectProgram(program):
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeInvalid, Reason: "program"}
	case credential != "" && !credentials.ValidName(credential):
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeInvalid, Reason: "credential"}
	}
	program = identity.NormalizeSubjectProgram(program)
	// A key for a program inside an installed package names its family, the
	// subject the window binds for that package's processes (ruling 40's
	// second addendum). The image's own signature is the evidence a packaged
	// script host is named by: Python from the Microsoft Store is one by its
	// python.exe.
	publisher := asks.Publisher{}
	var packaged string
	var ok bool
	err := whilePackageUnknown(ctx, func() (err error) {
		packaged, ok, err = identity.PackagedProgram(program)
		return err
	})
	if err != nil {
		// The program's package is not known now: no key is issued under
		// another address, and a later request reads again.
		slog.Warn("inference: a key was not issued: the program's package could not be read now", "program", program, "error", err)
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeUnavailable}
	}
	if ok {
		publisher = programPublisher(program)()
		program = packaged
	}
	// A key for a script host waits for the person (ruling 40 addendum),
	// before the operator's lock is taken.
	_, warning, scriptHost := asks.ScriptHostWarning(program, publisher)
	if scriptHost {
		switch reason := o.scriptHostKeyRefusal(ctx, caller, program, credential, publisher); reason {
		case "":
		case "unavailable":
			return iwire.KeyIssued{Outcome: iwire.EditOutcomeUnavailable}
		default:
			return iwire.KeyIssued{Outcome: iwire.EditOutcomeForbidden, Reason: reason}
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.holderRecords()
	if err != nil {
		o.report(err)
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeUnavailable}
	}
	for _, k := range o.keys.Keys {
		if held, ok := records[k.Name]; oasetup.SamePrograms(k.Program, program) && keyState(held, ok) == iwire.KeyStateActive {
			return iwire.KeyIssued{Outcome: iwire.EditOutcomeConflict, Reason: "active key"}
		}
	}
	if len(o.keys.Keys) >= 256 {
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeInvalid, Reason: "keys"}
	}
	name, key, err := mintLocalKey(program)
	if err != nil {
		o.report(err)
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeUnavailable}
	}
	stored := o.credentials.holder.StoreLocalKey(cwire.Subject{Account: caller.Account, Program: caller.Program}, cwire.Registration{Name: name, Kind: credentials.KindLocalKey,
		Scope: cwire.Scope{Targets: []string{"localhost"}, Consumers: []string{inference.Contract}}, Secret: []byte(key)})
	switch stored.Outcome {
	case cwire.StoreOutcomeStored:
	case cwire.StoreOutcomeNoSecureStore:
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeNoSecureStore}
	case cwire.StoreOutcomeExhausted:
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeInvalid, Reason: "holder exhausted"}
	default:
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeUnavailable, Reason: "holder:" + stored.Outcome.String()}
	}
	record := keyRecord{Program: program, Name: name, Credential: credential, IssuedUnixMS: time.Now().UnixMilli(), IssuedBy: caller.Program}
	o.keysMu.Lock()
	o.keys.Keys = append(slices.DeleteFunc(o.keys.Keys, func(k keyRecord) bool {
		held, ok := records[k.Name]
		return oasetup.SamePrograms(k.Program, program) && keyState(held, ok) != iwire.KeyStateActive
	}), record)
	o.keysMu.Unlock()
	if err := writeAtomically(filepath.Join(o.dir, inferenceKeysFile), o.keys); err != nil {
		o.report(err)
		o.keysMu.Lock()
		o.keys.Keys = o.keys.Keys[:len(o.keys.Keys)-1]
		o.keysMu.Unlock()
		o.credentials.holder.Revoke(cwire.Subject{Account: caller.Account, Program: caller.Program}, stored.Revision, name)
		return iwire.KeyIssued{Outcome: iwire.EditOutcomeUnavailable}
	}
	o.operatorChanged()
	// The result repeats the script-host warning beside the key.
	return iwire.KeyIssued{Outcome: iwire.EditOutcomeApplied, Reason: warning, Key: key, Record: &iwire.LocalKey{Program: program, Name: name, Credential: credential,
		IssuedUnixMs: record.IssuedUnixMS, IssuedBy: record.IssuedBy, State: iwire.KeyStateActive}}
}

func (o *inferenceOperator) RevokeKey(ctx context.Context, caller inference.Subject, program string) iwire.KeyRevoked {
	if word := o.gate(ctx, caller, inference.ActionKeyIssue); word != "" {
		return iwire.KeyRevoked{Outcome: inferenceEditRefusal(word)}
	}
	if !identity.ValidSubjectProgram(program) {
		return iwire.KeyRevoked{Outcome: iwire.EditOutcomeInvalid}
	}
	program = identity.NormalizeSubjectProgram(program)
	o.mu.Lock()
	defer o.mu.Unlock()
	records, err := o.holderRecords()
	if err != nil {
		o.report(err)
		return iwire.KeyRevoked{Outcome: iwire.EditOutcomeUnavailable}
	}
	outcome := revokeProgramKeys(o.keys.Keys, records, program, func(revision, name string) cwire.RevokeOutcome {
		return o.credentials.holder.Revoke(cwire.Subject{Account: caller.Account, Program: caller.Program}, revision, name).Outcome
	})
	// A revoke that stopped part way has still revoked the keys before it.
	o.operatorChanged()
	return iwire.KeyRevoked{Outcome: outcome}
}

func (o *inferenceOperator) Audit(ctx context.Context, caller inference.Subject, cursor, maxEntries int64) iwire.AuditPage {
	if word := o.gate(ctx, caller, inference.ActionAuditRead); word != "" {
		return iwire.AuditPage{Outcome: inferenceAuditRefusal(word), Entries: []iwire.AuditEntry{}, Next: cursor}
	}
	return o.journal.Page(cursor, maxEntries)
}

func (o *inferenceOperator) Requests(ctx context.Context, caller inference.Subject, cursor, maxEntries int64) iwire.RequestPage {
	if word := o.gate(ctx, caller, inference.ActionAuditRead); word != "" {
		return iwire.RequestPage{Outcome: inferenceAuditRefusal(word), Entries: []iwire.RequestEntry{}, Next: cursor}
	}
	return o.journal.Requests(cursor, maxEntries)
}
