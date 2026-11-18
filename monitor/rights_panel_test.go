package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go"
	wire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rightsservice "github.com/openabstractions/abstraction-rights/go/authorization"
)

const panelRightsAction = "abstraction.storage/content.read"

// panelRightsRuntime hosts a real decision policy whose operator authorization
// admits this test process only while allow is set and outage is clear.
func panelRightsRuntime(t *testing.T, allow, outage *atomic.Bool) *rights.DecisionPolicy {
	return panelRightsRuntimeWithDefinitions(t, allow, outage, nil)
}

func panelRightsRuntimeWithDefinitions(t *testing.T, allow, outage *atomic.Bool, definitions *rights.DefinitionCatalog) *rights.DecisionPolicy {
	return panelRightsRuntimeWithActions(t, allow, outage, definitions, []string{panelRightsAction})
}

func panelRightsRuntimeWithActions(t *testing.T, allow, outage *atomic.Bool, definitions *rights.DefinitionCatalog, actions []string, configure ...func(*rights.DecisionPolicy)) *rights.DecisionPolicy {
	t.Helper()
	skipWithoutProgramProof(t, "Program proof on macOS needs XPC (ruling 11)")
	policy, err := rights.LoadDecisionPolicyWithDefinitions(filepath.Join(t.TempDir(), "policy.json"), actions, definitions)
	if err != nil {
		t.Fatal(err)
	}
	for _, apply := range configure {
		apply(policy)
	}
	prefix := fixtureName("panel-rights")
	o := host.Options{Endpoint: listen.Endpoint(prefix), LogEndpoint: listen.Endpoint(prefix + "l"), ConfigEndpoint: listen.Endpoint(prefix + "c"),
		RightsPolicy: policy, RightsEndpoint: listen.Endpoint(prefix + "r"),
		RightsOperator: func(ctx context.Context, peer *identity.Peer) error {
			if outage.Load() {
				return errors.New("fixture operator decision unavailable")
			}
			process, err := peer.Process.AtLeast(listen.Program.Process)
			if err != nil || process.PID != os.Getpid() || !allow.Load() {
				return rightsservice.ErrOperatorForbidden
			}
			return ctx.Err()
		}}
	if definitions != nil {
		seen := map[string]bool{}
		for _, definition := range definitions.SelectorDefinitions() {
			if definition.Definition.Served && !seen[definition.Definition.Action] {
				seen[definition.Definition.Action] = true
				o.RightsActions = append(o.RightsActions, definition.Definition.Action)
			}
		}
	}
	onFixtureNamespace(t, &o)
	h, err := host.Listen(o)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		h.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runtime failed to stop")
		}
	})
	t.Setenv("ABSTRACTION_RUNTIME_ENDPOINT", o.Endpoint)
	trustPanelRuntime(t, o.Endpoint)
	return policy
}

// Device uses the observed row's exact subject through the ordinary Rights
// handler. This fixture changes only its disposable policy, with no wake holder.
func TestDeviceWakeOffUsesRightsRowSubjectAndOperatorAuthority(t *testing.T) {
	own(t)
	var allow, outage atomic.Bool
	allow.Store(true)
	const action = "abstraction.resource/hold"
	policy := panelRightsRuntimeWithActions(t, &allow, &outage, nil, []string{action})
	h := (&servicePanel{}).handler("test-key")
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	row := cardAwakeHold{Program: filepath.Clean(program), Account: "wake-row-account", Lease: "observed-lease"}
	target := wire.Subject{Account: row.Account, Program: row.Program}
	other := wire.Subject{Account: "different-account", Program: row.Program}
	list := func() wire.PolicyPage {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[wire.PolicyPage](t, r.Code, r.Body.Bytes())
	}
	edit := func(e rightsEdit) wire.PolicyEdit {
		r := panelRequest(t, h, "/rights", e)
		return decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes())
	}
	for _, subject := range []wire.Subject{target, other} {
		r := edit(rightsEdit{Edit: "set", Revision: list().Revision, Account: subject.Account, Program: subject.Program, Action: action, Resource: "awake", Permit: true})
		if r.Outcome != wire.PolicyEditOutcomeApplied {
			t.Fatalf("fixture grant %+v", r)
		}
	}
	revision := list().Revision
	revoke := rightsEdit{Edit: "revoke", Revision: revision, Account: row.Account, Program: row.Program, Action: action, Resource: "awake"}
	allow.Store(false)
	if r := list(); r.Outcome != wire.PolicyPageOutcomeForbidden || r.Revision != "" {
		t.Fatalf("read-only caller's operator read %+v", r)
	}
	if r := edit(revoke); r.Outcome != wire.PolicyEditOutcomeForbidden {
		t.Fatalf("read-only caller's revoke %+v", r)
	}
	allow.Store(true)
	outage.Store(true)
	if r := edit(revoke); r.Outcome != wire.PolicyEditOutcomeUnavailable {
		t.Fatalf("unavailable operator revoke %+v", r)
	}
	outage.Store(false)
	if got := policy.Decide(target, action, "awake").Outcome.String(); got != "permitted" {
		t.Fatalf("failed edits changed row permission: %s", got)
	}
	stale := revoke
	stale.Revision = "stale-revision"
	if r := edit(stale); r.Outcome != wire.PolicyEditOutcomeConflict {
		t.Fatalf("stale row revoke %+v", r)
	}
	if r := edit(revoke); r.Outcome != wire.PolicyEditOutcomeApplied || r.Revision == revision {
		t.Fatalf("row revoke %+v", r)
	}
	if got := policy.Decide(target, action, "awake").Outcome.String(); got != "not_granted" {
		t.Fatalf("row permission remains: %s", got)
	}
	if got := policy.Decide(other, action, "awake").Outcome.String(); got != "permitted" {
		t.Fatalf("another account's permission changed: %s", got)
	}
}

func TestServicePanelRightsOperator(t *testing.T) {
	own(t)
	var allow, outage atomic.Bool
	policy := panelRightsRuntime(t, &allow, &outage)
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	target := wire.Subject{Account: "panel-target-account", Program: filepath.Clean(program)}
	h := (&servicePanel{}).handler("test-key")
	list := func() wire.PolicyPage {
		r := panelRequest(t, h, "/rights?cursor=", nil)
		return decodePanel[wire.PolicyPage](t, r.Code, r.Body.Bytes())
	}
	edit := func(e rightsEdit) wire.PolicyEdit {
		r := panelRequest(t, h, "/rights", e)
		return decodePanel[wire.PolicyEdit](t, r.Code, r.Body.Bytes())
	}
	grant := func(revision string, permit bool) rightsEdit {
		return rightsEdit{Edit: "set", Revision: revision, Account: target.Account, Program: target.Program, Action: panelRightsAction, Resource: "sha256:panel", Permit: permit}
	}
	decision := func() string { return policy.Decide(target, panelRightsAction, "sha256:panel").Outcome.String() }

	if page := list(); page.Outcome != wire.PolicyPageOutcomeForbidden || page.Revision != "" || len(page.Catalog) != 0 {
		t.Fatalf("unauthorized list %+v", page)
	}
	if e := edit(grant("any-revision", true)); e.Outcome != wire.PolicyEditOutcomeForbidden || e.Revision != "" || e.Current != nil {
		t.Fatalf("unauthorized grant %+v", e)
	}
	if got := decision(); got != "not_granted" {
		t.Fatalf("refused panel grant changed policy: %s", got)
	}

	allow.Store(true)
	empty := list()
	if empty.Outcome != wire.PolicyPageOutcomePage || !empty.Complete || len(empty.Rules) != 0 || len(empty.Catalog) != 1 || empty.Catalog[0] != panelRightsAction {
		t.Fatalf("authorized list %+v", empty)
	}
	granted := edit(grant(empty.Revision, true))
	if granted.Outcome != wire.PolicyEditOutcomeApplied || granted.Current == nil || !granted.Current.Permit || granted.Revision == empty.Revision {
		t.Fatalf("panel grant %+v", granted)
	}
	if got := decision(); got != "permitted" {
		t.Fatalf("panel grant decision %s", got)
	}
	if stale := edit(grant(empty.Revision, false)); stale.Outcome != wire.PolicyEditOutcomeConflict || stale.Revision != granted.Revision || stale.Current == nil || !stale.Current.Permit {
		t.Fatalf("stale panel deny %+v", stale)
	}
	page := list()
	wantSubject := target
	wantSubject.Program = identity.NormalizeSubjectProgram(target.Program)
	if page.Outcome != wire.PolicyPageOutcomePage || page.Revision != granted.Revision || len(page.Rules) != 1 || page.Rules[0].Subject != wantSubject || !page.Rules[0].Permit {
		t.Fatalf("list after grant %+v", page)
	}
	denied := edit(grant(page.Revision, false))
	if denied.Outcome != wire.PolicyEditOutcomeApplied || denied.Current == nil || denied.Current.Permit {
		t.Fatalf("panel deny %+v", denied)
	}
	if got := decision(); got != "denied" {
		t.Fatalf("panel deny decision %s", got)
	}

	outage.Store(true)
	if page := list(); page.Outcome != wire.PolicyPageOutcomeUnavailable || len(page.Rules) != 0 {
		t.Fatalf("operator outage list %+v", page)
	}
	revoke := rightsEdit{Edit: "revoke", Revision: denied.Revision, Account: target.Account, Program: target.Program, Action: panelRightsAction, Resource: "sha256:panel"}
	if e := edit(revoke); e.Outcome != wire.PolicyEditOutcomeUnavailable || e.Revision != "" {
		t.Fatalf("operator outage revoke %+v", e)
	}
	if got := decision(); got != "denied" {
		t.Fatalf("unavailable revoke changed policy: %s", got)
	}
	outage.Store(false)
	if e := edit(revoke); e.Outcome != wire.PolicyEditOutcomeApplied || e.Current != nil {
		t.Fatalf("panel revoke %+v", e)
	}
	if got := decision(); got != "not_granted" {
		t.Fatalf("panel revoke decision %s", got)
	}
	if e := edit(rightsEdit{Edit: "set", Revision: denied.Revision, Account: target.Account, Program: target.Program, Action: "abstraction.unknown/action", Resource: "x", Permit: true}); e.Outcome != wire.PolicyEditOutcomeInvalid {
		t.Fatalf("uncatalogued panel grant %+v", e)
	}
	if page := list(); page.Outcome != wire.PolicyPageOutcomePage || len(page.Rules) != 0 {
		t.Fatalf("list after revoke %+v", page)
	}

	// The Panel's reason field uses the existing conditional public SetRuleFor
	// API. A Block may keep a lifetime (the App page's switch carries a timed
	// rule's remaining time onto it); an Allow lasts until removed (architect
	// ruling 31(b)). List projection reports what the service actually retained.
	timedAllow := grant(list().Revision, true)
	timedAllow.TTLMS, timedAllow.Why = 300000, "permission playground"
	if r := panelRequest(t, h, "/rights", timedAllow); r.Code != 400 {
		t.Fatalf("a timed Allow reached the service: %d %s", r.Code, r.Body.Bytes())
	}
	if got := decision(); got != "not_granted" {
		t.Fatalf("refused timed Allow changed policy: %s", got)
	}
	timed := grant(list().Revision, false)
	timed.TTLMS, timed.Why = 300000, "permission playground"
	if e := edit(timed); e.Outcome != wire.PolicyEditOutcomeApplied {
		t.Fatalf("timed permission %+v", e)
	}
	response := panelRequest(t, h, "/rights?cursor=", nil)
	view := decodePanel[policyPageView](t, response.Code, response.Body.Bytes())
	if len(view.Rules) != 1 || view.Rules[0].Why != timed.Why || view.Rules[0].Expires == "" || view.Rules[0].SetBy == nil {
		t.Fatalf("timed permission provenance %+v", view)
	}
	expires, err := time.Parse(time.RFC3339Nano, view.Rules[0].Expires)
	if err != nil || !expires.After(time.Now()) || expires.After(time.Now().Add(6*time.Minute)) {
		t.Fatalf("timed permission expiry %q: %v", view.Rules[0].Expires, err)
	}

	for _, bad := range []rightsEdit{
		{Edit: "grant", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x"},
		{Edit: "set", Revision: "r", Account: "a", Program: "relative/program", Action: panelRightsAction, Resource: "x"},
		{Edit: "set", Revision: "", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x"},
		{Edit: "set", Revision: "r", Account: "bad\naccount", Program: target.Program, Action: panelRightsAction, Resource: "x"},
		{Edit: "revoke", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x", Permit: true},
		{Edit: "set", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x", TTLMS: -1},
		{Edit: "set", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x", TTLMS: 31536000001},
		{Edit: "set", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x", Permit: true, TTLMS: 1},
		{Edit: "set", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x", Why: "bad\nreason"},
		{Edit: "revoke", Revision: "r", Account: "a", Program: target.Program, Action: panelRightsAction, Resource: "x", TTLMS: 1},
	} {
		if r := panelRequest(t, h, "/rights", bad); r.Code != 400 {
			t.Fatalf("invalid rights edit %+v reached the service: %d %s", bad, r.Code, r.Body.Bytes())
		}
	}
}
