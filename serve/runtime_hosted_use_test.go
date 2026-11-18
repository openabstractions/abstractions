package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	asks "github.com/openabstractions/abstraction-asks/go"
	credentials "github.com/openabstractions/abstraction-credentials/go"
	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	"github.com/openabstractions/abstraction-facade/go/grants"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstraction-rights/go/service/enforce"
	router "github.com/openabstractions/abstraction-router/go"
)

// hostedUseFixture is the runtime's rights and credentials deciders with one
// hosted server, deepseek, whose declaration names the Panel's key
// oa-panel-deepseek. asked records every first-use question admitted.
func hostedUseFixture(t *testing.T) (*runtimeCredentials, rwire.Subject, *[][2]string) {
	t.Helper()
	r, a, _ := inputAsks(t)
	if err := r.policy.RegisterAction(credentials.ActionApply); err != nil {
		t.Fatal(err)
	}
	catalog, err := grants.SelectorPermissionDefinitions(grants.SelectorServices{Credentials: true})
	if err != nil {
		t.Fatal(err)
	}
	r.policy.Definitions = catalog
	asked := &[][2]string{}
	r.firstUse = func(_ context.Context, s rwire.Subject, publisher func() asks.Publisher, action, resource string) string {
		*asked = append(*asked, [2]string{action, resource})
		return a.admitFirstUse(context.Background(), s, publisher, action, resource)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := &runtimeCredentials{runtimeRights: r, hostedCredential: func(host string) string {
		if host == "deepseek" {
			return "oa-panel-deepseek"
		}
		return ""
	}, hostBindings: &runtimeHostBindings{}}
	c.hostBindings.current.Store(&hostBindingPublication{view: hostBindingView{}})
	r.policy.CurrentHostBinding = c.hostBindings.currentHostBinding
	if err := r.policy.AdoptHostBindings(t.Context(), map[string]string{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.policy.Close)
	return c, rwire.Subject{Account: r.owner, Program: identity.CanonicalProgramPath(filepath.Clean(exe))}, asked
}

// A hosted name proved absent retains the account question. Repeating the
// lookup replays the same question.
func TestAbsentHostedServerFirstUseAsksOnceAboutItsAccount(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	account := credentials.ResourceFor("oa-panel-deepseek")
	var ids []string
	for range 2 {
		collector := &inference.Asked{}
		word, err := c.decideInference(inference.WithAsked(context.Background(), collector), subject, inference.ActionComplete, "host:deepseek")
		if err != nil || word != rwire.DecisionOutcomeNotGranted.String() {
			t.Fatalf("first use %q %v", word, err)
		}
		ids = append(ids, collector.IDs()...)
	}
	if len(*asked) != 2 || (*asked)[0] != [2]string{credentials.ActionApply, account} || (*asked)[1] != (*asked)[0] {
		t.Fatalf("questions %q, want the account's question each time", *asked)
	}
	if len(ids) != 2 || ids[0] == "" || ids[0] != ids[1] {
		t.Fatalf("question ids %q, want one question asked once", ids)
	}
	if err := c.policy.Set(bound, credentials.ActionApply, account, true); err != nil {
		t.Fatal(err)
	}
	if word, err := c.decideInference(context.Background(), subject, inference.ActionComplete, "host:deepseek"); err != nil || word != rwire.DecisionOutcomePermitted.String() {
		t.Fatalf("after Allow %q %v", word, err)
	}
	if refusal, err := c.standingInference(context.Background(), subject, "deepseek", ""); err != nil || refusal != "" {
		t.Fatalf("standing after Allow %q %v", refusal, err)
	}
	// An explicit complete rule on the server still decides first.
	if err := c.policy.Set(bound, inference.ActionComplete, "host:deepseek", false); err != nil {
		t.Fatal(err)
	}
	if word, _ := c.decideInference(context.Background(), subject, inference.ActionComplete, "host:deepseek"); word != rwire.DecisionOutcomeDenied.String() {
		t.Fatalf("complete deny %q", word)
	}
}

// Don't allow is the account's deny: remembered, and asked no more.
func TestHostedServerDontAllowIsRemembered(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	if err := c.policy.Set(bound, credentials.ActionApply, credentials.ResourceFor("oa-panel-deepseek"), false); err != nil {
		t.Fatal(err)
	}
	collector := &inference.Asked{}
	word, err := c.decideInference(inference.WithAsked(context.Background(), collector), subject, inference.ActionComplete, "host:deepseek")
	if err != nil || word != rwire.DecisionOutcomeDenied.String() || len(*asked) != 0 || len(collector.IDs()) != 0 {
		t.Fatalf("after Don't allow %q %v, questions %q", word, err, *asked)
	}
	if refusal, _ := c.standingInference(context.Background(), subject, "deepseek", ""); refusal != "rights:denied" {
		t.Fatalf("standing %q", refusal)
	}
}

func TestSelectedHostedBindingAsksAgainAfterReplacement(t *testing.T) {
	r, a, book := inputAsks(t)
	t.Cleanup(r.policy.Close)
	a.applied = &appliedEffects{path: filepath.Join(t.TempDir(), "first-use-effects.json"), report: a.report}
	r.firstUseHost = a.admitSelectedHostFirstUse
	if err := r.policy.RegisterAction(credentials.ActionApply); err != nil {
		t.Fatal(err)
	}
	const (
		name       = "deepseek"
		resource   = "host:" + name
		credential = "fixture-account"
	)
	bindings := &runtimeHostBindings{}
	r.policy.CurrentHostBinding = bindings.currentHostBinding
	c := &runtimeCredentials{runtimeRights: r, hostBindings: bindings, hostedCredential: func(string) string { return credential }}
	routes := router.New()
	a.servers = routes.Hosts
	publish := func(binding string) {
		host := router.NewHosted(name, "https://fixture.invalid/v1", router.WireOpenAICompatible, credential)
		host.BindingID = binding
		routes.SetHosts(host)
		bindings.current.Store(&hostBindingPublication{view: hostBindingView{name: {binding: binding, serving: true}}})
	}
	publish("B1")
	if err := r.policy.AdoptHostBindings(t.Context(), map[string]string{name: "B1"}); err != nil {
		t.Fatal(err)
	}
	bound := rwire.Subject{Account: r.owner, Program: appProgram("hosted-first-use")}
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	if err := r.policy.Set(bound, credentials.ActionApply, credentials.ResourceFor(credential), true); err != nil {
		t.Fatal(err)
	}
	decide := func(binding string, want rwire.DecisionOutcome, ask bool) string {
		t.Helper()
		ctx := enforce.WithExpectedHostBinding(t.Context(), name, binding)
		asked := &inference.Asked{}
		word, err := c.decideInference(inference.WithAsked(ctx, asked), subject, inference.ActionComplete, resource)
		ids := asked.IDs()
		if err != nil || word != want.String() || len(ids) > 1 || (len(ids) == 1) != ask {
			t.Fatalf("binding %s outcome=%q err=%v questions=%v", binding, word, err, ids)
		}
		if !ask {
			return ""
		}
		record, found, err := book.ApplicationRecord(ids[0])
		if err != nil || !found || !record.Pending() {
			t.Fatalf("selected question %+v found=%v err=%v", record, found, err)
		}
		permission, ok := asks.PermissionForRecord(r.owner, record)
		if !ok || len(permission.Targets) != 1 || permission.Targets[0].Action != inference.ActionComplete ||
			permission.Targets[0].Resource != resource {
			t.Fatalf("selected question target %+v", record)
		}
		return ids[0]
	}
	first := decide("B1", rwire.DecisionOutcomeNotGranted, true)
	if _, _, err := book.AnswerApplication(first, "allow"); err != nil {
		t.Fatal(err)
	}
	before, err := r.policy.OperatorSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	panel := rwire.Subject{Account: r.owner, Program: appProgram("panel")}
	if edit, err := a.applyOperatorAllow(t.Context(), panel, before.Revision, first, func() error { return nil }); err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("first selected Allow %+v %v", edit, err)
	}
	decide("B1", rwire.DecisionOutcomePermitted, false)
	publish("B2")
	if second := decide("B2", rwire.DecisionOutcomeNotGranted, true); second == first {
		t.Fatal("replacement replayed the old Allow")
	}
	bindings.current.Store(&hostBindingPublication{})
	decide("B2", rwire.DecisionOutcomeUnavailable, false)

	// Advance across a present generation during the policy read. Two
	// separate absence answers would miss this publication displacement.
	bindings.current.Store(&hostBindingPublication{view: hostBindingView{}})
	r.policy.CurrentHostBinding = func(host string) (string, bool) {
		bindings.current.Store(&hostBindingPublication{view: hostBindingView{name: {binding: "B2", serving: true}}})
		current, known := bindings.currentHostBinding(host)
		bindings.current.Store(&hostBindingPublication{view: hostBindingView{}})
		return current, known
	}
	asked := &inference.Asked{}
	word, err := c.decideInference(inference.WithAsked(t.Context(), asked), subject, inference.ActionComplete, resource)
	if err != nil || word != rwire.DecisionOutcomeUnavailable.String() || len(asked.IDs()) != 0 {
		t.Fatalf("displaced absence outcome=%q err=%v questions=%v", word, err, asked.IDs())
	}
}

func TestHostedFallbackRequiresCompleteServingView(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	if err := c.policy.Set(bound, credentials.ActionApply, credentials.ResourceFor("oa-panel-deepseek"), true); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		view hostBindingView
		want rwire.DecisionOutcome
	}{
		{name: "known absence", view: hostBindingView{}, want: rwire.DecisionOutcomePermitted},
		{name: "unavailable serving view", want: rwire.DecisionOutcomeUnavailable},
	} {
		t.Run(row.name, func(t *testing.T) {
			c.hostBindings.current.Store(&hostBindingPublication{view: row.view})
			word, err := c.decideInference(t.Context(), subject, inference.ActionComplete, "host:deepseek")
			if err != nil || word != row.want.String() || len(*asked) != 0 {
				t.Fatalf("outcome=%q err=%v questions=%v", word, err, *asked)
			}
		})
	}
}

// A local server keeps its own complete question.
func TestLocalServerKeepsItsCompleteQuestion(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	if word, _ := c.decideInference(inference.WithAsked(context.Background(), &inference.Asked{}), subject, inference.ActionComplete, "host:modelhost"); word != rwire.DecisionOutcomeNotGranted.String() {
		t.Fatalf("local %q", word)
	}
	if len(*asked) != 1 || (*asked)[0] != [2]string{inference.ActionComplete, "host:modelhost"} {
		t.Fatalf("questions %q", *asked)
	}
}

// OpenAbstractions' own read of a key the person just entered (the router's
// model listing) decides quietly: no question appears (architect ruling C).
func TestOwnKeyCheckAsksNobody(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	word, err := c.decideQuietly(context.Background(), cwire.Subject{Account: bound.Account, Program: bound.Program}, credentials.ActionApply, credentials.ResourceFor("oa-panel-deepseek"))
	if err != nil || word != rwire.DecisionOutcomeNotGranted.String() || len(*asked) != 0 {
		t.Fatalf("quiet decision %q %v, questions %q", word, err, *asked)
	}
	if word, _ := c.decide(context.Background(), cwire.Subject{Account: bound.Account, Program: bound.Program}, credentials.ActionApply, credentials.ResourceFor("oa-panel-deepseek")); word != rwire.DecisionOutcomeNotGranted.String() || len(*asked) != 1 {
		t.Fatalf("the asking decision is unchanged: %q %q", word, *asked)
	}
}

// The DeepSeek preset serves chat only. R10 registered chat, embed,
// transcription, speech and image for it; an existing registration is read
// within the preset, and a new one writes only chat.
func TestHostedPresetServerRegistersOnlyItsProfiles(t *testing.T) {
	const deepseek = "https://api.deepseek.com/v1"
	all := []string{"chat", "embed", "transcription", "speech", "image"}
	for name, declared := range map[string][]string{"new": nil, "existing": all} {
		if got := entryProfiles(true, "openai-compatible", deepseek, declared); !slices.Equal(got, []string{"chat"}) {
			t.Fatalf("%s DeepSeek server serves %v", name, got)
		}
	}
	if got := entryProfiles(true, "openai-compatible", "https://llm.example.com/v1", nil); !slices.Equal(got, all) {
		t.Fatalf("a custom hosted server keeps its wire's profiles: %v", got)
	}
	if got := entryProfiles(false, "llamacpp", "http://127.0.0.1:8080", nil); !slices.Equal(got, all) {
		t.Fatalf("a local server keeps its profiles: %v", got)
	}
	file := newHostFile(iwire.HostEntry{Name: "deepseek", Hosted: true, Kind: "openai-compatible", Base: deepseek, Credential: "oa-panel-deepseek"}, "operator")
	if entry := file.hostEntry(); !slices.Equal(entry.Profiles, []string{"chat"}) {
		t.Fatalf("stored entry %v", entry.Profiles)
	}
	host, err := file.routerHost()
	if err != nil || !slices.Equal(host.HostProfiles(), []string{"chat"}) {
		t.Fatalf("router host %v %v", host, err)
	}
}

// twoAccountRouter is a router with two serving hosts for deepseek-chat, in
// the order named, each under its own declared key, and nothing local.
// Its standing reader is the runtime's, for the subject bound.
func twoAccountRouter(t *testing.T, c *runtimeCredentials, bound rwire.Subject, order ...string) *router.Router {
	t.Helper()
	listing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"id":"deepseek-chat"}]}`))
	}))
	t.Cleanup(listing.Close)
	credential := map[string]string{"deepseek": "oa-panel-deepseek", "second": "oa-panel-second"}
	c.hostedCredential = func(host string) string { return credential[host] }
	var hosts []*router.Host
	view := hostBindingView{}
	for _, name := range order {
		h := router.NewHosted(name, listing.URL+"/v1", router.WireOpenAICompatible, credential[name])
		h.BindingID = "fixture-" + name
		view[name] = hostBindingDeclaration{binding: h.BindingID, serving: true}
		hosts = append(hosts, h)
	}
	c.hostBindings.current.Store(&hostBindingPublication{view: view})
	r := router.New(hosts...)
	r.UseCredentials(func(context.Context, string, string, string) (map[string]string, error) {
		return map[string]string{"Authorization": "Bearer fixture"}, nil
	})
	r.Survey()
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	r.UseHostedStanding(func(ctx context.Context, host string) router.HostedStanding {
		return c.hostedStandingOf(ctx, subject, host)
	})
	return r
}

// routeAndDecide routes deepseek-chat across both accounts for the caller and
// decides complete on the server taken, as admission does. It returns the
// server and the decision.
func routeAndDecide(t *testing.T, c *runtimeCredentials, r *router.Router, bound rwire.Subject) (string, string) {
	t.Helper()
	allowed := []string{"deepseek", "second"}
	d, _ := r.RouteFor(context.Background(), router.Request{Model: "deepseek-chat", Hosts: &allowed})
	if d.Verdict != router.Hosted {
		t.Fatalf("verdict %s: %s", d.Verdict, d.Why)
	}
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	binding, known := c.hostBindings.currentHostBinding(d.Host)
	if !known || binding == "" {
		t.Fatal("router selected a host without a serving binding")
	}
	ctx := enforce.WithExpectedHostBinding(t.Context(), d.Host, binding)
	word, err := c.decideInference(inference.WithAsked(ctx, &inference.Asked{}), subject, inference.ActionComplete, inference.ResourceHost(d.Host))
	if err != nil {
		t.Fatal(err)
	}
	return d.Host, word
}

// A program allowed to complete on DeepSeek is routed there when a second
// host serves the same model and ranks first.
func TestHostedRouteTakesTheAllowedHostWithoutAsking(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	r := twoAccountRouter(t, c, bound, "second", "deepseek")
	if err := c.policy.Set(bound, inference.ActionComplete, "host:deepseek", true); err != nil {
		t.Fatal(err)
	}
	host, word := routeAndDecide(t, c, r, bound)
	if host != "deepseek" || word != rwire.DecisionOutcomePermitted.String() || len(*asked) != 0 {
		t.Fatalf("routed to %s, %s, questions %q", host, word, *asked)
	}
}

// A credential alone neither ranks nor permits a serving host. The selected
// host raises one complete question. Reading standings asks nobody.
func TestHostedRouteAsksAboutTheSelectedHost(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	r := twoAccountRouter(t, c, bound, "second", "deepseek")
	for _, name := range []string{"oa-panel-deepseek", "oa-panel-second"} {
		if err := c.policy.Set(bound, credentials.ActionApply, credentials.ResourceFor(name), true); err != nil {
			t.Fatal(err)
		}
	}
	host, word := routeAndDecide(t, c, r, bound)
	if host != "second" || word != rwire.DecisionOutcomeNotGranted.String() {
		t.Fatalf("routed to %s, %s", host, word)
	}
	if len(*asked) != 1 || (*asked)[0] != [2]string{inference.ActionComplete, "host:second"} {
		t.Fatalf("questions %q, want the selected host's one question", *asked)
	}
}

// A denied host is ranked after an undecided one, which asks.
func TestHostedRoutePassesOverADeniedHost(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	r := twoAccountRouter(t, c, bound, "deepseek", "second")
	if err := c.policy.Set(bound, inference.ActionComplete, "host:deepseek", false); err != nil {
		t.Fatal(err)
	}
	host, word := routeAndDecide(t, c, r, bound)
	if host != "second" || word != rwire.DecisionOutcomeNotGranted.String() {
		t.Fatalf("routed to %s, %s", host, word)
	}
	if len(*asked) != 1 || (*asked)[0] != [2]string{inference.ActionComplete, "host:second"} {
		t.Fatalf("questions %q", *asked)
	}
	// A credential permission leaves the complete deny in place.
	if err := c.policy.Set(bound, credentials.ActionApply, credentials.ResourceFor("oa-panel-deepseek"), true); err != nil {
		t.Fatal(err)
	}
	subject := inference.Subject{Account: bound.Account, Program: bound.Program}
	if got := c.hostedStandingOf(context.Background(), subject, "deepseek"); got != router.HostedRefused {
		t.Fatalf("standing %v", got)
	}
}

// A caller ctx binds no peer for keeps the ordinary order.
func TestHostedStandingWithoutAPeerIsUndecided(t *testing.T) {
	c, bound, asked := hostedUseFixture(t)
	if err := c.policy.Set(bound, credentials.ActionApply, credentials.ResourceFor("oa-panel-deepseek"), true); err != nil {
		t.Fatal(err)
	}
	if got := c.hostedStanding(context.Background(), "deepseek"); got != router.HostedUndecided || len(*asked) != 0 {
		t.Fatalf("standing %v, questions %q", got, *asked)
	}
}
