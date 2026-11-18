package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	credentials "github.com/openabstractions/abstraction-credentials/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	rights "github.com/openabstractions/abstraction-rights/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

type hostRuleCommandService struct{ *inferenceservice.Host }

func (s hostRuleCommandService) OperatorAvailable() bool { return s.Operator != nil }

func bindFixtureHostRights(t *testing.T, p *runtimeProviders, r *runtimeRights) {
	t.Helper()
	p.hostBindings = &runtimeHostBindings{rights: r}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	r.policy.HostDamaged = p.hostBindings.hostDamaged
	r.policy.HostBindingComing = p.hostBindings.hostBindingComing
	if err := p.reconcileHostBindings(t.Context(), true); err != nil {
		t.Fatal(err)
	}
}

// The hosted command boundary has one declaration writer. The full runtime's
// application/Asks directory is independent of these operator-owned assertions.
func hostRuleCommandEndpoint(t *testing.T, operator *inferenceOperator) []string {
	t.Helper()
	options, _ := isolatedRuntime(t)
	endpoint, err := inferenceEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := inference.New(inference.Config{Router: operator.router, Decide: operator.credentials.decideInference,
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "unavailable"
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.Close() })
	service, err := inferenceservice.ListenForPlacement(endpoint, provider, inference.ExecutionThisComputer)
	if err != nil {
		t.Fatal(err)
	}
	service.Operator = operator
	config := host.Options{Endpoint: options.endpoint, LogEndpoint: options.logEndpoint, ConfigEndpoint: options.configEndpoint,
		ConfigWithoutMachine: true, Inference: hostRuleCommandService{service}, InferenceEndpoint: endpoint,
		Sink: remoteTestSink(func(logstore.Record) error { return nil })}
	config.ConfigStore, config.ConfigUserKey = isolatedConfigStore(t.TempDir())
	runtime, err := host.Listen(config)
	if err != nil {
		service.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runtime.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		runtime.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	self := testProgram(t)
	return []string{"--endpoint", options.endpoint, "--runtime-program", self, "--timeout", "10s"}
}

func TestAddHostFinalSurveySeesNewHostedCredentialRule(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := "all-rules"
		if partial {
			name = "partial-rule-write"
		}
		t.Run(name, func(t *testing.T) {
			r := testRights(t, t.TempDir())
			actions := []string{ActionProviderManage, inference.ActionHostManage, credentials.ActionApply}
			if !partial {
				actions = append(actions, inference.ActionComplete)
			}
			if err := r.install(actions, []installationRule{{inference.ActionHostManage, credentials.ResourceAccount}}); err != nil {
				t.Fatal(err)
			}
			var listings, earlyRefusals atomic.Int64
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/models" || req.Header.Get("Authorization") != "Bearer fixture-secret" {
					t.Errorf("listing path/auth: %s %q", req.URL.Path, req.Header.Get("Authorization"))
					http.Error(w, "invalid", 400)
					return
				}
				listings.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-fixture"}]}`))
			}))
			defer fixture.Close()
			p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"), supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Errorf("provider: %v", err) }}
			bindFixtureHostRights(t, p, r)
			ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			modelRouter := router.New()
			modelRouter.UseCredentials(func(_ context.Context, consumer, credential, target string) (map[string]string, error) {
				if consumer != router.CredentialConsumer || credential != "deepseek" || target != "127.0.0.1" {
					t.Errorf("credential target: %q %q %q", consumer, credential, target)
				}
				rule := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: r.operators[0]}, credentials.ActionApply, credentials.ResourceFor(credential))
				if rule.Outcome != rwire.RuleReadOutcomeFound || !rule.Record.Rule.Permit {
					earlyRefusals.Add(1)
					return nil, &router.CredentialRefusal{Outcome: "not_granted", Name: credential}
				}
				return map[string]string{"Authorization": "Bearer fixture-secret"}, nil
			})
			var ruleErrors []error
			o := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: r}, providers: p, router: modelRouter, ceilings: ceilings, report: func(err error) { ruleErrors = append(ruleErrors, err) }}
			p.Watch(func() {
				if err := o.refreshHosts(t.Context()); err != nil {
					t.Error(err)
				}
			})
			p.remotesChanged = func() error { return o.refreshHosts(t.Context()) }
			_, revision, err := p.read()
			if err != nil {
				t.Fatal(err)
			}
			caller := inference.Subject{Account: r.owner, Program: r.operators[0]}
			entry := iwire.HostEntry{Name: "deepseek", Hosted: true, Kind: router.WireOpenAICompatible, Base: fixture.URL, Credential: "deepseek", Profiles: []string{"chat"}, Ceiling: &iwire.CeilingLimit{TokensPerDay: 1000}}
			var change iwire.HostChange
			var commandEndpoint []string
			if !partial && statusTransportProvesProgram(t) {
				commandEndpoint = hostRuleCommandEndpoint(t, o)
				out, err := runInference(t, append([]string{"server", "add", entry.Name, "--base", entry.Base, "--api", entry.Kind,
					"--credential", entry.Credential, "--tokens-per-day", "1000", "--modalities", "chat", "--json"}, commandEndpoint...)...)
				if err != nil || json.Unmarshal([]byte(out), &change) != nil {
					t.Fatalf("hosted server add: %v\n%s", err, out)
				}
			} else {
				change = o.AddHost(context.Background(), caller, revision, entry)
			}
			if change.Outcome != iwire.EditOutcomeApplied || (partial != strings.HasPrefix(change.Reason, "rules:")) {
				t.Fatalf("add outcome %+v", change)
			}
			if earlyRefusals.Load() < 1 || listings.Load() != 1 {
				t.Fatalf("survey order: early refusals=%d successful listings=%d", earlyRefusals.Load(), listings.Load())
			}
			decision, _ := modelRouter.Route(router.Request{Model: "deepseek-fixture"})
			if decision == nil || decision.Verdict != router.Hosted || decision.Host != "deepseek" {
				t.Fatalf("final model route %+v", decision)
			}
			hosts := o.Hosts(context.Background(), caller)
			if commandEndpoint != nil {
				out, err := runInference(t, append([]string{"server", "list", "--json"}, commandEndpoint...)...)
				if err != nil || json.Unmarshal([]byte(out), &hosts) != nil {
					t.Fatalf("hosted server list: %v\n%s", err, out)
				}
			}
			if hosts.Outcome != iwire.ListOutcomePage || len(hosts.Hosts) != 1 || !hosts.Hosts[0].Up {
				t.Fatalf("durable host state %+v", hosts)
			}
			state := hosts.Hosts[0]
			if state.Entry.Name != entry.Name || !state.Entry.Hosted || state.Entry.Kind != entry.Kind || state.Entry.Base != entry.Base ||
				state.Entry.Credential != entry.Credential || len(state.Entry.Profiles) != 1 || state.Entry.Profiles[0] != "chat" || state.Entry.DeclaredBy != declaredByOperator ||
				state.Entry.Ceiling == nil || state.Entry.Ceiling.TokensPerDay != 1000 || state.Spend == nil || state.Spend.Day == "" {
				t.Fatalf("hosted command projection: %+v", state)
			}
			if !partial {
				for _, rule := range [][2]string{{inference.ActionComplete, inference.ResourceHost(entry.Name)}, {credentials.ActionApply, credentials.ResourceFor(entry.Credential)}} {
					read := r.policy.ReadRule(rwire.Subject{Account: r.owner, Program: r.operators[0]}, rule[0], rule[1])
					if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit || read.Record.Why != hostAddWhy {
						t.Fatalf("hosted command rule %v: %+v", rule, read)
					}
				}
			}
			if partial && len(ruleErrors) == 0 {
				t.Fatal("partial rule write was not reported")
			}
			if !partial && len(ruleErrors) != 0 {
				t.Fatalf("unexpected rule errors %v", ruleErrors)
			}
		})
	}
}

func TestRegistryHostDeclarationEstablishesInferenceRules(t *testing.T) {
	r := testRights(t, t.TempDir())
	if err := r.install([]string{ActionProviderManage, inference.ActionComplete, credentials.ActionApply},
		[]installationRule{{ActionProviderManage, credentials.ResourceAccount}}); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
		report: func(err error) { t.Errorf("provider: %v", err) }}
	bindFixtureHostRights(t, p, r)
	o := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: r}, providers: p,
		report: func(err error) { t.Errorf("operator: %v", err) }}
	registry := &runtimeRegistry{providers: p, operator: o}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: "fixture", Hosted: true, Kind: "openai-compatible", Base: "https://fixture.invalid", Credential: "fixture-key"}
	caller := inference.Subject{Account: r.owner, Program: r.operators[0]}
	result := registry.Declare(context.Background(), caller, revision, hostDeclaration(entry).wire())
	if result.Outcome != wire.DeclarationEditOutcomeApplied || result.Reason != "" {
		t.Fatalf("declaration: %+v", result)
	}
	for _, grant := range []struct{ action, resource string }{
		{inference.ActionComplete, inference.ResourceHost(entry.Name)},
		{credentials.ActionApply, credentials.ResourceFor(entry.Credential)},
	} {
		read := r.policy.ReadRule(rwire.Subject{Account: caller.Account, Program: caller.Program}, grant.action, grant.resource)
		if read.Outcome != rwire.RuleReadOutcomeFound || !read.Record.Rule.Permit {
			t.Errorf("missing %s on %s: %+v", grant.action, grant.resource, read)
		}
	}
}

func TestRuntimeHostBindingsCarryRetireAndKeepRemovalReceipt(t *testing.T) {
	for _, owner := range []struct {
		name string
		path bool
	}{{"same declarer", true}, {"shared operator label", false}} {
		t.Run(owner.name, func(t *testing.T) {
			ctx := t.Context()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
				t.Fatal(err)
			}
			var activity []logstore.Record
			r.useLogs(remoteTestSink(func(row logstore.Record) error {
				activity = append(activity, row)
				return nil
			}))
			p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
				supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
				report: func(err error) { t.Errorf("provider: %v", err) }}
			bindFixtureHostRights(t, p, r)
			_, revision, err := p.read()
			if err != nil {
				t.Fatal(err)
			}
			entry := iwire.HostEntry{Name: "fixture", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
			declarer := declaredByOperator
			if owner.path {
				declarer = r.self().Program
			}
			first := p.add(revision, newHostFile(entry, declarer))
			if first.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("add fixture host: %+v", first)
			}
			before, ok := p.hostBindings.currentHostBinding(entry.Name)
			if before == "" || !ok {
				t.Fatal("added host was absent from the checked serving view")
			}
			o := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: r}}
			subject := r.self()
			resource := inference.ResourceHost(entry.Name)
			rules := []declaredRule{{subject, subject.Program, inference.ActionComplete, resource, hostAddWhy}}
			if err := o.writeDeclaredRules(ctx, rules, true, before); err != nil {
				t.Fatal(err)
			}
			entry.Base = "https://replacement.fixture.invalid"
			replacement := p.replace(first.Revision, newHostFile(entry, declarer))
			if replacement.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("replace fixture host: %+v", replacement)
			}
			after, ok := p.hostBindings.currentHostBinding(entry.Name)
			if !ok || after == "" || after == before {
				t.Fatal("replacement did not publish its own binding")
			}
			want := rwire.DecisionOutcomeNotGranted
			if owner.path {
				want = rwire.DecisionOutcomePermitted
			}
			if got := r.policy.Decide(subject, inference.ActionComplete, resource); got.Outcome != want {
				t.Fatalf("replacement decision %+v, want %s", got, want)
			}
			if err := o.writeDeclaredRules(ctx, rules, true, after); err != nil {
				t.Fatal(err)
			}
			if got := r.policy.Decide(subject, inference.ActionComplete, resource); got.Outcome != want {
				t.Fatalf("generic declaration changed the replacement's authority: %+v, want %s", got, want)
			}
			removed := p.remove(replacement.Revision, entry.Name)
			if removed.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("remove fixture host: %+v", removed)
			}
			if name, ok := p.hostBindings.currentHostBinding(entry.Name); name != "" || !ok {
				t.Fatalf("verified absence: %q, %t", name, ok)
			}
			if owner.path {
				if len(activity) != 1 || activity[0].Attrs["oa_event"] != retiredHostActivity ||
					activity[0].Attrs["program"] != subject.Program || activity[0].Attrs["host"] != entry.Name || activity[0].Attrs["undo"] != "" {
					t.Fatalf("settled removal Activity: %+v", activity)
				}
			} else if len(activity) != 0 {
				t.Fatalf("removing the unpermitted replacement produced Activity: %+v", activity)
			}
			added, binding := p.declareAdmitted(ctx, removed.Revision, newHostFile(entry, declarer), nil, false)
			if added.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("add fixture host again: %+v", added)
			}
			if err := o.writeDeclaredRules(ctx, rules, true, binding); err != nil {
				t.Fatal(err)
			}
			if got := r.policy.Decide(subject, inference.ActionComplete, resource); got.Outcome != rwire.DecisionOutcomeNotGranted {
				t.Fatalf("a new declaration restored an old permit: %+v", got)
			}
		})
	}
}

func TestDeclaredHostRulesRequireTheCommittedBinding(t *testing.T) {
	for _, canonical := range []bool{false, true} {
		name := "legacy file"
		if canonical {
			name = "canonical registry"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{inference.ActionComplete, credentials.ActionApply}, nil); err != nil {
				t.Fatal(err)
			}
			p, directory, _ := registry3LegacyFixture(t)
			if canonical {
				directory.hostBindingOwner.Store(p)
			} else {
				p.registrationDirectory = nil
			}
			bindFixtureHostRights(t, p, r)
			o := &inferenceOperator{providers: p, credentials: &runtimeCredentials{runtimeRights: r}}
			subject := r.self()
			entry := iwire.HostEntry{Name: "bound-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid", Credential: "fixture-key"}
			_, revision, err := p.read()
			if err != nil {
				t.Fatal(err)
			}
			added, binding := p.declareAdmitted(ctx, revision, newHostFile(entry, declaredByOperator), nil, false)
			matches := func(change wire.DeclarationChange, binding string) {
				t.Helper()
				actual, known := p.hostBindings.currentHostBinding(entry.Name)
				if change.Outcome != wire.DeclarationEditOutcomeApplied || !known || binding == "" || binding != actual {
					t.Fatalf("the edit did not identify its serving binding: %+v, %q, current %q, known %t", change, binding, actual, known)
				}
			}
			matches(added, binding)
			entry.Base = "https://replacement.fixture.invalid"
			replaced, current := p.declareAdmitted(ctx, added.Revision, newHostFile(entry, declaredByOperator), nil, true)
			matches(replaced, current)
			if current == binding {
				t.Fatal("replacement reused the earlier binding")
			}
			resource := inference.ResourceHost(entry.Name)
			rules := o.hostRuleList(inference.Subject{Account: subject.Account, Program: subject.Program}, entry)
			for _, unavailable := range []string{"", "different-fixture-binding"} {
				if err := o.writeDeclaredRules(ctx, rules, false, unavailable); err == nil {
					t.Fatal("a batch without this edit's binding succeeded")
				}
				if got := r.policy.ReadRule(subject, inference.ActionComplete, resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
					t.Fatalf("unproven host batch wrote a permit: %+v", got)
				}
			}
			if got := r.policy.Decide(subject, credentials.ActionApply, credentials.ResourceFor(entry.Credential)); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the credential grant was unavailable after an unrelated refusal: %+v", got)
			}
			if err := o.writeDeclaredRules(ctx, rules, false, current); err != nil {
				t.Fatal(err)
			}
			if got := r.policy.Decide(subject, inference.ActionComplete, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the exact committed binding received no permit: %+v", got)
			}
		})
	}
}

// An Allow answered while the host view is withdrawn is completed by the
// runtime: a caller whose deadline ends first reads unavailable, and the
// Allow saves once the view publishes, so the app's next request is allowed
// with no second question. OpenCode's Allow, answered while the Presenter
// re-registered the model host, once was neither saved nor asked again.
func TestHostBoundAllowSavesAfterPublication(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	f := newOperatorAllowFixture(t, []string{action})
	r := f.a.rights
	t.Cleanup(r.close)
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: "adoption-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	if added := p.add(revision, newHostFile(entry, filepath.Join(t.TempDir(), "declarer.exe"))); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatal(added)
	}
	b := &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	p.hostBindings = b
	f.a.hostBindingOwner = p
	r.policy.CurrentHostBinding = b.currentHostBinding
	b.current.Store(&hostBindingPublication{adopting: true})
	resource := inference.ResourceHost(entry.Name)
	q := f.question(t, action, resource)
	if _, outcome, err := f.a.book.AnswerApplication(q.ID, "allow"); err != nil || outcome != "answered" {
		t.Fatal(outcome, err)
	}
	// Adoption stays held past a caller deadline that has already passed.
	waiting, cancel := context.WithDeadline(ctx, time.Now())
	defer cancel()
	if got, err := f.a.applyOperatorAllow(waiting, f.panel, f.revision(t), q.ID, ctx.Err); got.Outcome != rwire.PolicyEditOutcomeUnavailable || err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("host Allow at caller deadline: %+v %v", got, err)
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("the Allow saved before the host view published: %+v", got)
	}
	b.current.Store(&hostBindingPublication{})
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got, err := f.a.applyOperatorAllow(ctx, f.panel, f.revision(t), q.ID, ctx.Err); err != nil || got.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("the Allow after the publication: %+v %v", got, err)
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the published host did not receive the person's Allow: %+v", got)
	}
}

func TestHostPermissionAdoptionJoinWithoutStartupSignal(t *testing.T) {
	b := &runtimeHostBindings{}
	p := &runtimeProviders{hostBindings: b}
	finish, err := p.joinStartupHostMutation(t.Context(), true)
	if err != nil || finish == nil {
		t.Fatalf("optional startup signal blocked an operation: %v", err)
	}
	finish()
	b.current.Store(&hostBindingPublication{adopting: true})
	waiting, stop := context.WithCancel(t.Context())
	stop()
	if release, err := p.joinStartupHostMutation(waiting, true); release != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("an active adoption without a join signal was bypassed: %v", err)
	}
	joined := make(chan error, 1)
	go func() {
		finish, err := p.joinStartupHostMutation(t.Context(), true)
		if finish != nil {
			finish()
		}
		joined <- err
	}()
	b.swapCurrent(b.current.Load(), &hostBindingPublication{})
	if err := <-joined; err != nil {
		t.Fatalf("the join after the adoption: %v", err)
	}
}

func TestRuntimeFirstUseAllowHoldsForItsDeclaredHostBinding(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	f := newOperatorAllowFixture(t, []string{action})
	r := f.a.rights
	t.Cleanup(r.close)
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
		report: func(err error) { t.Log(err) }}
	bindFixtureHostRights(t, p, r)
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: "trial-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	first := p.add(revision, newHostFile(entry, filepath.Join(t.TempDir(), "declarer.exe")))
	if first.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("add fixture host: %+v", first)
	}
	resource := inference.ResourceHost(entry.Name)
	q := f.question(t, action, resource)
	if _, _, err := f.a.book.AnswerApplication(q.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	edit, err := f.a.applyOperatorAllow(ctx, f.panel, f.revision(t), q.ID, ctx.Err)
	if err != nil || edit.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("apply first-use answer: %+v, %v", edit, err)
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("original host decision: %+v", got)
	}
	dir := p.dir
	p.dir = filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(p.dir, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, false); err == nil {
		t.Fatal("an unreadable registry was reported as known")
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("unreadable registry decision: %+v", got)
	}
	p.dir = dir
	entry.Base = "https://other.fixture.invalid"
	replacement := p.replace(first.Revision, newHostFile(entry, filepath.Join(t.TempDir(), "other-declarer.exe")))
	if replacement.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("replace fixture host: %+v", replacement)
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("replacement host decision: %+v", got)
	}
	if err := r.policy.Set(f.target, action, resource, true); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("explicit person rule: %+v", got)
	}
	if err := r.policy.Set(f.target, action, resource, false); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(f.target, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("name-keyed Block: %+v", got)
	}
}

func TestRuntimeHostRightsWaitForVerifiedStartupAdoption(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	subject := r.self()
	entry := iwire.HostEntry{Name: "startup-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	resource := inference.ResourceHost(entry.Name)
	const other = "legacy-unrelated"
	for name, permit := range map[string]bool{resource: true, inference.ResourceHost("blocked"): false, other: true} {
		if err := r.policy.Set(subject, action, name, permit); err != nil {
			t.Fatal(err)
		}
	}
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Error(err) }}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	if added := p.add(revision, newHostFile(entry, declaredByOperator)); added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("add startup host: %+v", added)
	}
	// This is the runtime's window between attaching the resolver and the
	// registry reconcile. No decision or install move can use a flat Allow.
	p.hostBindings = &runtimeHostBindings{rights: r}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	checkBefore := func() {
		t.Helper()
		permit := r.policy.Decide(subject, action, resource)
		block := r.policy.Decide(subject, action, inference.ResourceHost("blocked"))
		unrelated := r.policy.Decide(subject, action, other)
		if permit.Outcome != rwire.DecisionOutcomeUnavailable || block.Outcome != rwire.DecisionOutcomeDenied || unrelated.Outcome != rwire.DecisionOutcomePermitted {
			t.Fatalf("pre-adoption decisions: %+v / %+v / %+v", permit, block, unrelated)
		}
		if _, restorable := r.policy.ReadRuleForRestore(ctx, subject, action, resource); restorable {
			t.Fatal("an unknown-origin Allow could be copied before upgrade")
		}
	}
	checkBefore()
	if err := os.WriteFile(p.disabledPath, []byte("fixture unreadable"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, true); err == nil {
		t.Fatal("unreadable registry started legacy permit adoption")
	}
	checkBefore()
	if err := os.Remove(p.disabledPath); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("decision after verified adoption: %+v", got)
	}
	if _, restorable := r.policy.ReadRuleForRestore(ctx, subject, action, resource); restorable {
		t.Fatal("adopted bound Allow could be copied")
	}
}

func TestHostPermissionAdoptionRequiresACompleteRegistryRead(t *testing.T) {
	for _, failure := range []string{"malformed declaration", "failed declaration read", "warm set-aside read failure"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			const action = inference.ActionComplete
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			subject := r.self()
			for _, name := range []string{"existing", "on-demand", "verified-off", "absent"} {
				if err := r.policy.Set(subject, action, inference.ResourceHost(name), true); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := os.ReadFile(r.path)
			if err != nil {
				t.Fatal(err)
			}
			p, directory, program := registry3LegacyFixture(t)
			existingDir := p.dir
			for _, name := range []string{"existing", "verified-off"} {
				entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
				registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
			}
			registry3WriteLegacy(t, p.dir, registry3LegacyFile("on-demand", program))
			if err := p.disable("verified-off"); err != nil {
				t.Fatal(err)
			}
			incomplete := filepath.Join(p.dir, "unreadable.json")
			if failure == "warm set-aside read failure" {
				incomplete = setAsideFolder(directory.v3.dir)
				if _, _, _, _, err := directory.programProviderSnapshotWithHolds(ctx, true); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(incomplete, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			switch failure {
			case "failed declaration read":
				p.dir = incomplete
			default:
				// The listing still accepts its independently valid rows.
				if listed, _, err := p.read(); err != nil || len(listed) != 3 {
					t.Fatalf("valid declaration listing: %v, %v", listed, err)
				}
			}
			p.hostBindings = &runtimeHostBindings{rights: r}
			r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
			if err := p.reconcileHostBindings(ctx, true); err == nil {
				t.Fatal("incomplete Registry entered host permission adoption")
			}
			if current, err := os.ReadFile(r.path); err != nil || !bytes.Equal(current, raw) {
				t.Fatalf("an incomplete view changed the Rights policy: %v", err)
			}
			if binding, known := p.hostBindings.currentHostBinding("absent"); binding != "" || known {
				t.Fatalf("an incomplete view attested absence: %q, %t", binding, known)
			}
			if got := r.policy.Decide(subject, action, inference.ResourceHost("existing")); got.Outcome != rwire.DecisionOutcomeUnavailable {
				t.Fatalf("an incomplete view decided the prior permit: %+v", got)
			}
			p.dir = existingDir
			if err := os.Remove(incomplete); err != nil {
				t.Fatal(err)
			}
			directory.hostBindingOwner.Store(p)
			if err := p.reconcileHostBindings(ctx, false); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"existing", "on-demand"} {
				if got := r.policy.Decide(subject, action, inference.ResourceHost(name)); got.Outcome != rwire.DecisionOutcomePermitted {
					t.Fatalf("the declared host %s received no permit after repair: %+v", name, got)
				}
			}
			for _, name := range []string{"verified-off", "absent"} {
				if binding, known := p.hostBindings.currentHostBinding(name); binding != "" || !known {
					t.Fatalf("checked absence for %s: %q, %t", name, binding, known)
				}
				if got := r.policy.Decide(subject, action, inference.ResourceHost(name)); got.Outcome != rwire.DecisionOutcomeNotGranted {
					t.Fatalf("obsolete legacy permit for %s: %+v", name, got)
				}
			}
			// A Registry route still visible to inference must be
			// reconciled before an absent declaration can be credited.
			hosts, err := routerHostsObserved(p, nil)
			if err != nil || len(hosts) != 1 || hosts[0].Name != "existing" {
				t.Fatalf("fixture route: %v, %v", hosts, err)
			}
			p.hostBindings.router = router.New(hosts...)
			if err := os.Remove(filepath.Join(p.installation, "existing.json")); err != nil {
				t.Fatal(err)
			}
			if err := p.reconcileHostBindings(ctx, false); err == nil {
				t.Fatal("an outstanding declaration route was treated as absent")
			}
			if binding, known := p.hostBindings.currentHostBinding("existing"); binding != "" || known {
				t.Fatalf("an unmatched route attested absence: %q, %t", binding, known)
			}
		})
	}
}

func TestRemovedHostPermitRetiresDespiteUnrelatedDamageAndNewDeclarer(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	var activity []logstore.Record
	r.useLogs(remoteTestSink(func(row logstore.Record) error {
		activity = append(activity, row)
		return nil
	}))
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
	bindFixtureHostRights(t, p, r)
	const name = "removal-fixture"
	entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	added := p.add(revision, newHostFile(entry, r.self().Program))
	if added.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("fixture declaration: %+v", added)
	}
	subject := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "requester.exe")}
	resource := inference.ResourceHost(name)
	rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
	const question = "61616161616161616161616161616161"
	reply, err := r.policy.ApplyFirstUseAllow(ctx, r.policy.ReadRule(subject, action, resource).Revision, []rwire.PolicyRule{rule},
		rights.RuleEdit{By: r.self(), Permit: &rule.Permit, Exact: true}, question, []string{question}, ctx.Err)
	if err != nil || reply.Outcome != rwire.PolicyEditOutcomeApplied {
		t.Fatalf("first-use fixture Allow: %+v, %v", reply, err)
	}
	if err := os.WriteFile(filepath.Join(p.dir, "unrelated.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, false); err != nil {
		t.Fatal(err)
	}
	if !p.hostBindings.hostDamaged("unrelated") {
		t.Fatal("unrelated damage not observed")
	}
	if got := r.policy.Decide(subject, action, inference.ResourceHost("unrelated")); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("unrelated damaged host decision: %+v", got)
	}
	_, revision, err = p.read()
	if err != nil {
		t.Fatal(err)
	}
	removed := p.removeWith(revision, name, func(path string, observed []byte, next any) error {
		return providerMutator(ctx, nil)(path, observed, next)
	})
	if removed.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("removal: %+v", removed)
	}
	if got := r.policy.ReadRule(subject, action, resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
		t.Fatalf("removed host permit stayed: %+v", got)
	}
	found := false
	for _, row := range activity {
		if row.Attrs["host"] == name {
			found = true
		}
	}
	if !found {
		t.Fatalf("removed host wrote no activity line: %+v", activity)
	}
	_, revision, err = p.read()
	if err != nil {
		t.Fatal(err)
	}
	again := p.add(revision, newHostFile(entry, filepath.Join(t.TempDir(), "new-declarer.exe")))
	if again.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("new declarer declaration: %+v", again)
	}
	if err := p.reconcileHostBindings(ctx, false); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(subject, action, resource); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("new declarer inherited the removed host permit: %+v", got)
	}
}

func TestHostBlockStaysInForceThroughDamageRepairAndNewDeclarer(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, _, _ := registry3LegacyFixture(t)
	const name = "blocked-fixture"
	resource := inference.ResourceHost(name)
	entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://one.fixture.invalid"}
	registry3WriteLegacy(t, p.dir, newHostFile(entry, declaredByOperator))
	p.hostBindings = &runtimeHostBindings{rights: r, router: router.New()}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	r.policy.HostDamaged = p.hostBindings.hostDamaged
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	blocked := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "blocked.exe")}
	permitted := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "permitted.exe")}
	if err := r.policy.Set(blocked, action, resource, false); err != nil {
		t.Fatal(err)
	}
	binding, known := p.hostBindings.currentHostBinding(name)
	if !known || binding == "" {
		t.Fatal("missing initial binding")
	}
	rule := rwire.PolicyRule{Subject: permitted, Action: action, Resource: resource, Permit: true}
	if _, err := r.policy.EnsureRules(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: r.self(), Why: hostAddWhy, HostBinding: binding}, ctx.Err); err != nil {
		t.Fatal(err)
	}
	// Lower damage leaves the higher server and its exact permit intact.
	if err := os.WriteFile(filepath.Join(p.installation, name+".json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(permitted, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("higher server: %+v", got)
	}
	fallback := entry
	fallback.Base = "https://lower.fixture.invalid"
	registry3WriteLegacy(t, p.installation, newHostFile(fallback, declaredByOperator))
	file := filepath.Join(p.dir, name+".json")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(blocked, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("damaged host block: %+v", got)
	}
	if got := r.policy.Decide(permitted, action, resource); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("damaged host permit: %+v", got)
	}
	if err := os.WriteFile(file, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(blocked, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("repaired host block: %+v", got)
	}
	other := entry
	other.Base = "https://two.fixture.invalid"
	registry3WriteLegacy(t, p.dir, newHostFile(other, filepath.Join(t.TempDir(), "new-declarer.exe")))
	if err := publishDeclarationRoutes(t, p); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(blocked, action, resource); got.Outcome != rwire.DecisionOutcomeDenied {
		t.Fatalf("new declarer block: %+v", got)
	}
	if got := r.policy.Decide(permitted, action, resource); got.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("replacement inherited exact grant: %+v", got)
	}
	if got := r.policy.ReadRule(blocked, action, resource); got.Outcome != rwire.RuleReadOutcomeFound || got.Record == nil {
		t.Fatalf("block record changed: %+v", got)
	}
}

func TestRuntimeHostRightsFailClosedWithoutARegistry(t *testing.T) {
	skipWithoutScreenSession(t)
	options, _ := isolatedRuntime(t)
	options.engineCheck = true // no platform store or installation manifests
	if err := os.WriteFile(filepath.Join(options.stateDir, providersDir), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := composeRights(options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	const action = inference.ActionComplete
	resource := inference.ResourceHost("startup-host")
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	if err := r.policy.Set(r.self(), action, resource, true); err != nil {
		t.Fatal(err)
	}
	report := func(error) {}
	credentials, err := composeCredentials(options, r, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(credentials.close)
	runtime, err := composeInference(t.Context(), options, credentials, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	if runtime.providers != nil || r.policy.CurrentHostBinding == nil {
		t.Fatal("degraded startup did not install its unavailable binding reader")
	}
	if ready, err := runtime.providers.adoptHostsBeforeReady(t.Context(), report); ready != nil || err != nil {
		t.Fatalf("degraded startup: ready signal present=%t, adoption=%v", ready != nil, err)
	}
	if binding, known := r.policy.CurrentHostBinding("startup-host"); binding != "" || known {
		t.Fatalf("unreadable registry reported %q, %t", binding, known)
	}
	if got := r.policy.Decide(r.self(), action, resource); got.Outcome != rwire.DecisionOutcomeUnavailable {
		t.Fatalf("legacy host permission after degraded startup: %+v", got)
	}
}

// A failed Registry read leaves the host binding unproved, and Chat@3 waits
// for a later checked read. Paired hosts are a separate listing: their
// outage leaves the local binding published.
func TestRuntimeChatRecoversAfterCheckedHostReadFails(t *testing.T) {
	skipWithoutScreenSession(t)
	upstream, sends := fakeOllama(t)
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": upstream.URL})
	t.Cleanup(func() { declarationEnv = saved })
	if err := os.MkdirAll(filepath.Join(options.stateDir, "inference"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(options.stateDir, "inference", inferenceHostsFile), []byte(`{"declared":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const action = inference.ActionComplete
	resource := inference.ResourceHost("ollama")
	r, err := composeRights(options)
	closeRightsAtCleanup(t, r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	report := func(err error) { t.Log(err) }
	questions, err := composeOpenAsks(t, options, r, report)
	if err != nil {
		t.Fatal(err)
	}
	c, err := composeCredentials(options, r, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.close)
	composed, err := composeInference(t.Context(), options, c, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := composed.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := composed.BindChatV3LogicalOwner("fixture-host-recovery"); err != nil {
		t.Fatal(err)
	}
	p := composed.providers
	if p == nil || p.hostBindings == nil {
		t.Fatal("runtime did not compose checked host bindings")
	}
	var closed, faulting atomic.Bool
	var restoredReads atomic.Int32
	readPaired := func() ([]*router.Host, error) {
		if closed.Load() {
			return nil, io.ErrClosedPipe
		}
		// The route list is complete; the Registry read that proves the
		// binding after it fails once.
		if faulting.CompareAndSwap(true, false) {
			return nil, os.WriteFile(p.disabledPath, []byte("["), 0o600)
		}
		return nil, nil
	}
	fault := func(on bool) {
		t.Helper()
		faulting.Store(on)
		if !on {
			if err := os.Remove(p.disabledPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		}
	}
	p.setPairedHostsWithContext(readPaired, func(ctx context.Context) ([]*router.Host, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		hosts, err := readPaired()
		if err == nil {
			restoredReads.Add(1)
		}
		return hosts, err
	})
	if _, err := p.adoptHostsBeforeReady(ctx, report); err != nil {
		t.Fatal(err)
	}
	subject := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "chat-client.exe")}
	caller := inference.Subject{Account: subject.Account, Program: subject.Program}
	binding, known := p.hostBindings.currentHostBinding("ollama")
	if !known || binding == "" {
		t.Fatalf("initial fixture binding = %q, known %t", binding, known)
	}
	permit := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
	edit := rights.RuleEdit{By: r.self(), Why: hostAddWhy, HostBinding: binding}
	if written, err := r.policy.EnsureRules(ctx, []rwire.PolicyRule{permit}, edit, ctx.Err); err != nil || len(written) != 1 || !written[0] {
		t.Fatalf("persisting fixture host Allow: %v, %v", written, err)
	}
	if decision := r.decide(ctx, subject, action, resource); decision.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("saved bound fixture Allow: %+v", decision)
	}
	policyBefore, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	assertNoQuestions := func() {
		t.Helper()
		if records, _, err := questions.book.ApplicationHistory(); err != nil || len(records) != 0 {
			t.Fatalf("checked host outage asked for permission: %v, %v", records, err)
		}
	}
	start := func(key string) iwire.Admission {
		return checkedStartFixture(composed.provider, ctx, caller, "chat3", "fixture-chat:1b", "", "", key)
	}
	serveCtx, cancel := context.WithCancel(ctx)
	served := make(chan error, 1)
	go func() { served <- composed.Serve(serveCtx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-served; err != nil {
			t.Error(err)
		}
	})
	if err := composed.operator.refreshHostsContext(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := start("before-fault"); got.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("healthy fixture Chat@3 admission: %+v", got)
	}
	eventuallyInTest(t, "initial Chat@3 dispatch", func() bool { return sends.Load() == 1 })
	closed.Store(true)
	if err := composed.operator.refreshHostsContext(ctx, true); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("checked paired read returned %v", err)
	}
	if current, known := p.hostBindings.currentHostBinding("ollama"); !known || current != binding {
		t.Fatalf("a paired outage withdrew the local binding: %q, known %t", current, known)
	}
	closed.Store(false)
	if err := composed.operator.refreshHostsContext(ctx, true); err != nil {
		t.Fatal(err)
	}
	if got := start("paired-outage"); got.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("Chat@3 after a paired outage: %+v", got)
	}
	eventuallyInTest(t, "Chat@3 dispatch after a paired outage", func() bool { return sends.Load() == 2 })
	redial := &inventoryProvenance{providers: p}
	sources := []storageservice.DesignatedSource{{Program: "fixture-inventory-source"}}
	// Allow the fixture's recovery worker to publish a checked view to the test.
	for _, event := range []struct {
		name string
		wake func()
	}{
		{"answered-redial", func() { redial.observeSourceAnswers(sources, nil) }},
		{"bound-arrival", p.hostBindings.requestRecovery},
		{"router-survey", func() {
			if err := composed.router.SurveyContext(ctx); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		priorSends := sends.Load()
		fault(true)
		_ = composed.operator.refreshHostsContext(ctx, true)
		if got := start("fault-" + event.name); got.Outcome == iwire.StartOutcomeAccepted || got.Operation != "" {
			t.Fatalf("%s: Chat@3 during unproved binding: %+v", event.name, got)
		}
		if sends.Load() != priorSends {
			t.Fatalf("%s: Chat@3 dispatched through the unproved binding", event.name)
		}
		assertNoQuestions()

		// Feed the same recovered-source observation consumed by inventory
		// composition without requiring a second native fixture process.
		redial.observeSourceAnswers(sources, []string{sources[0].Program})
		reads := restoredReads.Load()
		published := p.hostBindings.hostBindingChanged()
		fault(false)
		if event.name == "router-survey" {
			// The previous checked survey remains retained, but its
			// cancellation must not end the independently requested read.
			oldCtx, cancelOld := context.WithCancel(ctx)
			cancelOld()
			p.startupEngineSurvey.Store(&startupHostSurveyScope{lifetime: oldCtx})
		}
		event.wake()
		select {
		case <-published:
		case <-testWait(t):
			t.Fatalf("%s: no checked publication after recovery event", event.name)
		}
		if current, known := p.hostBindings.currentHostBinding("ollama"); !known || current != binding || restoredReads.Load() == reads {
			t.Fatalf("%s: recovery view %q, known %t, checked reads since restore %d", event.name, current, known, restoredReads.Load()-reads)
		}
		if event.name == "router-survey" {
			// The callback may wake before the successful refresh's own
			// survey returns and releases its now-current scope.
			eventuallyInTest(t, "completed checked refresh releases the old survey scope", func() bool {
				return p.startupEngineSurvey.Load() == nil
			})
		}
		if after, err := os.ReadFile(r.path); err != nil || !bytes.Equal(after, policyBefore) {
			t.Fatalf("checked host recovery changed the saved permission: %v", err)
		}
		if got := start("recovered-" + event.name); got.Outcome != iwire.StartOutcomeAccepted {
			t.Fatalf("%s: Chat@3 with the verified binding restored: %+v", event.name, got)
		}
		eventuallyInTest(t, "recovered Chat@3 dispatch", func() bool { return sends.Load() == priorSends+1 })
		// Scope each failure and recovery to a separate event cohort.
		eventuallyInTest(t, "host recovery owner exits its attempt", func() bool {
			p.hostBindings.recoveryMu.Lock()
			defer p.hostBindings.recoveryMu.Unlock()
			return !p.hostBindings.healing && !p.hostBindings.healQueued
		})
	}
	priorSends := sends.Load()
	if err := r.policy.Set(subject, action, resource, false); err != nil {
		t.Fatal(err)
	}
	if got := start("after-block"); got.Outcome != iwire.StartOutcomeNotPermitted || got.Reason != "rights:denied" || got.Operation != "" {
		t.Fatalf("Chat@3 with a saved Block: %+v", got)
	}
	if sends.Load() != priorSends {
		t.Fatalf("Chat@3 dispatched after a saved Block: %d sends", sends.Load())
	}
	assertNoQuestions()
}

func TestHostBindingRecoveryWaitsForAnotherEventAfterFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		b := &runtimeHostBindings{recovery: make(chan struct{}, 1)}
		entered := make(chan struct{}, 8)
		release := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			b.recover(ctx, func(ctx context.Context) {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		}()
		b.requestRecovery()
		<-entered
		b.requestRecovery()
		b.requestRecovery()
		release <- struct{}{}
		synctest.Wait()
		if pending := len(entered); pending != 0 {
			t.Fatalf("a failed heal scheduled another attempt: %d queued", pending)
		}
		b.requestRecovery()
		<-entered
		// An event after this attempt read the failure must survive and
		// coalesce with a second source's queued recovery request.
		b.requestSourceRecovery()
		b.requestSourceRecovery()
		release <- struct{}{}
		<-entered
		release <- struct{}{}
		synctest.Wait()
		if pending := len(entered); pending != 0 {
			t.Fatalf("source recovery attempts did not coalesce: %d queued", pending)
		}
		b.requestRecovery()
		<-entered
		cancel()
		<-done
	})
}

const recoveryFixtureHost = "checked-recovery-host"

func checkedHostRecoveryFixture(t *testing.T) (*runtimeProviders, *inferenceOperator) {
	t.Helper()
	p, directory, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: recoveryFixtureHost, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	routes := router.New()
	p.hostBindings = &runtimeHostBindings{rights: r, router: routes, startedView: make(chan struct{}), recovery: make(chan struct{}, 1)}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	directory.hostBindingOwner.Store(p)
	ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p, &inferenceOperator{providers: p, router: routes, ceilings: ceilings, report: p.report}
}

func TestCheckedRefreshKeepsCanceledSurveyUntilBindingPublication(t *testing.T) {
	p, o := checkedHostRecoveryFixture(t)
	ctx := t.Context()
	if err := o.refreshHostsContext(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	before, known := p.hostBindings.currentHostBinding(recoveryFixtureHost)
	if !known || before == "" {
		t.Fatalf("initial fixture binding = %q, known %t", before, known)
	}
	// Paired hosts are a separate listing: their failed read leaves the
	// local binding published.
	p.setPairedHosts(func() ([]*router.Host, error) { return nil, io.ErrClosedPipe })
	if err := o.refreshHostsContext(ctx, false); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("failed paired observation = %v", err)
	}
	if current, known := p.hostBindings.currentHostBinding(recoveryFixtureHost); !known || current != before {
		t.Fatalf("a paired outage withdrew the local binding: %q, known %t", current, known)
	}
	oldCtx, cancelOld := context.WithCancel(ctx)
	prior := &startupHostSurveyScope{lifetime: oldCtx}
	p.startupEngineSurvey.Store(prior)
	cancelOld()
	p.setPairedHosts(func() ([]*router.Host, error) {
		// The route list is complete, but the next independent Registry
		// read still has to prove it before publishing the binding.
		return nil, os.WriteFile(p.disabledPath, []byte("["), 0o600)
	})
	published := p.hostBindings.hostBindingChanged()
	if err := o.refreshHostsContext(ctx, false); err != nil {
		t.Fatalf("collecting the complete route list: %v", err)
	}
	if got := p.startupEngineSurvey.Load(); got != prior || prior.finished.Load() {
		t.Fatal("a failed final Registry read retired the prior canceled survey")
	}
	if current, known := p.hostBindings.currentHostBinding(recoveryFixtureHost); known || current != "" || p.hostBindings.routerFailed.Load() {
		t.Fatalf("expected an unproved binding after complete routes: %q, known %t, router failed %t", current, known, p.hostBindings.routerFailed.Load())
	}
	select {
	case <-published:
		t.Fatal("the failed final Registry read woke waiters as a complete publication")
	default:
	}
	p.setPairedHosts(nil)
	if err := os.Remove(p.disabledPath); err != nil {
		t.Fatal(err)
	}
	if err := o.refreshHostsContext(ctx, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-published:
	default:
		t.Fatal("a complete publication did not wake its waiter")
	}
	if current, known := p.hostBindings.currentHostBinding(recoveryFixtureHost); !known || current != before || p.startupEngineSurvey.Load() != nil {
		t.Fatalf("complete live refresh did not retire the prior survey: binding %q, known %t, scope held %t", current, known, p.startupEngineSurvey.Load() != nil)
	}
}

func startCheckedHostRecoveryFixture(t *testing.T, p *runtimeProviders, o *inferenceOperator) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.hostBindings.recover(ctx, func(ctx context.Context) {
			if err := o.refreshHostsContext(ctx, false); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-done })
}

func TestHostPermissionAdoptionKeepsOneRightsWakeAcrossRegistryWriter(t *testing.T) {
	for _, during := range []string{"checked refresh", "adoption publication"} {
		t.Run(during, func(t *testing.T) {
			p, o := checkedHostRecoveryFixture(t)
			b := p.hostBindings
			b.startedRights = make(chan struct{})
			r := b.rights
			resource := inference.ResourceHost(recoveryFixtureHost)
			if err := r.policy.Set(r.self(), inference.ActionComplete, resource, true); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(r.path)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.path, []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			if err := p.reconcileHostBindings(ctx, true); err == nil {
				t.Fatal("the unreadable policy did not fail initial adoption")
			}
			if published := b.current.Load(); published == nil || !published.rightsPending {
				t.Fatalf("initial exact Registry view: %+v", published)
			}
			writers := make(chan func(), 1)
			if during == "checked refresh" {
				p.setPairedHosts(func() ([]*router.Host, error) {
					finish := p.reserveStartupHostMutation()
					if finish == nil {
						return nil, errors.New("fixture Registry writer was refused")
					}
					writers <- finish
					return nil, nil
				})
			} else {
				// An actual Registry generation change can displace the
				// observation even after the policy replacement has started.
				r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
					b.fence(0)
				}}
			}
			if err := os.WriteFile(r.path, original, 0600); err != nil {
				t.Fatal(err)
			}
			if err := r.policy.CheckState(ctx); err != nil {
				t.Fatal(err)
			}
			refreshed := make(chan error, 1)
			settled := make(chan struct{})
			go func() {
				defer close(settled)
				b.recover(ctx, func(ctx context.Context) {
					refreshed <- o.refreshHostsContext(ctx, false)
				})
			}()
			defer func() { cancel(); <-settled }()
			// This is the only wake. The writer release has no observer.
			b.requestRightsRecovery()
			select {
			case err := <-refreshed:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal("the checked Rights event did not reach the Router refresh")
			}
			if during == "checked refresh" {
				select {
				case finish := <-writers:
					select {
					case <-b.startedRights:
						finish()
						t.Fatal("Rights became ready while the Registry writer was held")
					default:
					}
					finish()
				default:
					t.Fatal("the refresh did not overlap its fixture writer")
				}
			}
			select {
			case <-b.startedRights:
			case <-ctx.Done():
				t.Fatal("the only Rights wake was lost at the Registry handoff")
			}
			if binding, known := b.currentHostBinding(recoveryFixtureHost); !known || binding == "" {
				t.Fatalf("recovered host binding: %q, known %t", binding, known)
			}
			if got := r.policy.Decide(r.self(), inference.ActionComplete, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the exact recovery lost the original permit: %+v", got)
			}
		})
	}
}

func TestHostBindingRecoveryAfterDirectRegistryReadFailure(t *testing.T) {
	p, o := checkedHostRecoveryFixture(t)
	ctx := t.Context()
	if err := o.refreshHostsContext(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	binding, known := p.hostBindings.currentHostBinding(recoveryFixtureHost)
	if !known || binding == "" {
		t.Fatalf("initial fixture binding = %q, known %t", binding, known)
	}
	r := p.hostBindings.rights
	subject := r.self()
	action, resource := inference.ActionComplete, inference.ResourceHost(recoveryFixtureHost)
	rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
	if written, err := r.policy.EnsureRules(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: subject, Why: hostAddWhy, HostBinding: binding}, ctx.Err); err != nil || len(written) != 1 || !written[0] {
		t.Fatalf("persisting fixture host Allow: %v, %v", written, err)
	}
	before, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p.disabledPath, []byte("["), 0o600); err != nil {
		t.Fatal(err)
	}
	var invalid *json.SyntaxError
	if _, _, err := p.readCachedContext(ctx); !errors.As(err, &invalid) {
		t.Fatalf("direct Registry read = %v", err)
	}
	if got := r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomeUnavailable || p.hostBindings.routerFailed.Load() {
		t.Fatalf("direct read failure = %+v, router failed %t", got, p.hostBindings.routerFailed.Load())
	}
	published := p.hostBindings.hostBindingChanged()
	if err := os.Remove(p.disabledPath); err != nil {
		t.Fatal(err)
	}
	startCheckedHostRecoveryFixture(t, p, o)
	p.hostBindings.requestRecovery()
	select {
	case <-published:
	case <-testWait(t):
		t.Fatal("bound-arrival event did not heal the direct Registry read")
	}
	if current, known := p.hostBindings.currentHostBinding(recoveryFixtureHost); !known || current != binding {
		t.Fatalf("restored binding = %q, known %t", current, known)
	}
	if after, err := os.ReadFile(r.path); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("direct Registry recovery changed the saved permission: %v", err)
	}
	if got := r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("decision with recovered Registry: %+v", got)
	}
}

func TestHostBindingRecoveryRequiresLiveProofBeforeFirstView(t *testing.T) {
	p, o := checkedHostRecoveryFixture(t)
	ctx := t.Context()
	readCtx, cancelRead := context.WithCancel(ctx)
	defer cancelRead()
	p.setPairedHostsWithContext(func() ([]*router.Host, error) { return nil, nil }, func(ctx context.Context) ([]*router.Host, error) {
		cancelRead()
		return nil, ctx.Err()
	})
	published := p.hostBindings.hostBindingChanged()
	if err := o.refreshHostsContext(readCtx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled checked refresh = %v", err)
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.hostBindings.startedView:
		t.Fatal("the canceled observation qualified the first view")
	case <-published:
		t.Fatal("the canceled observation published a checked binding")
	default:
	}
	if binding, known := p.hostBindings.currentHostBinding(recoveryFixtureHost); binding != "" || known || !p.hostBindings.routerFailed.Load() {
		t.Fatalf("startup read escaped its fence: %q, known %t, router failed %t", binding, known, p.hostBindings.routerFailed.Load())
	}
	policyPath := p.hostBindings.rights.path
	before, err := os.ReadFile(policyPath)
	if err != nil {
		t.Fatal(err)
	}
	finalCtx, cancelFinal := context.WithCancel(ctx)
	defer cancelFinal()
	var finalRead, canceledDuringRead bool
	registrationDirectory := p.registrationDirectory
	p.setPairedHostsWithContext(func() ([]*router.Host, error) { return nil, nil }, func(context.Context) ([]*router.Host, error) {
		finalRead = true
		return nil, nil
	})
	p.registrationDirectory = func() *applicationDirectory {
		if finalRead {
			canceledDuringRead = true
			cancelFinal()
		}
		return registrationDirectory()
	}
	if err := o.refreshHostsContext(finalCtx, false); !errors.Is(err, context.Canceled) || !canceledDuringRead {
		t.Fatalf("cancellation during the final Registry read = %v, reached %t", err, canceledDuringRead)
	}
	if after, err := os.ReadFile(policyPath); err != nil || !bytes.Equal(before, after) {
		t.Fatalf("canceled final proof changed the initial policy: %v", err)
	}
	select {
	case <-p.hostBindings.startedView:
		t.Fatal("the final Registry read qualified the first view after cancellation")
	case <-published:
		t.Fatal("the canceled final Registry read published a checked binding")
	default:
	}
	p.registrationDirectory = registrationDirectory
	p.setPairedHosts(nil)
	startCheckedHostRecoveryFixture(t, p, o)
	p.hostBindings.requestSourceRecovery()
	select {
	case <-p.hostBindings.startedView:
	case <-testWait(t):
		t.Fatal("a later live source event did not qualify the first view")
	}
	if binding, known := p.hostBindings.currentHostBinding(recoveryFixtureHost); binding == "" || !known || p.hostBindings.routerFailed.Load() {
		t.Fatalf("first checked publication = %q, known %t, router failed %t", binding, known, p.hostBindings.routerFailed.Load())
	}
}

func TestRuntimeSetupProductUpgradeKeepsHostAllowWithoutAsking(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	f := newDeclarerFixture(t)
	t.Cleanup(f.r.close)
	if err := f.r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	questions, err := composeOpenAsks(t, options, f.r, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	bindFixtureHostRights(t, f.p, f.r)
	panel := f.program("Abstraction Panel.exe")
	d := setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir())
	d.Contracts, d.Resources, d.Models = []string{inference.Contract}, []string{"profile:chat"}, []string{"fixture-chat"}
	f.declare(t, panel, d)
	assertProduct := func() string {
		t.Helper()
		standing, file := f.listed(t, "example-image")
		binding, known := f.p.hostBindings.currentHostBinding("example-image")
		if standing != wire.ProductStandingProduct || !known || binding == "" || binding != file.bindingID() {
			t.Fatalf("model host standing %v, binding %q, known %t", standing, binding, known)
		}
		return binding
	}
	before := assertProduct()
	subject := rwire.Subject{Account: f.r.owner, Program: f.program("openabstractions.exe")}
	resource := inference.ResourceHost("example-image")
	rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
	if err := f.r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: f.r.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	d.Arguments = append(d.Arguments, "--idle", "10m")
	f.declare(t, panel, d)
	if after := assertProduct(); after == before {
		t.Fatal("the Setup replacement did not change the binding")
	}
	if got := f.r.decideAsking(ctx, subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("product upgrade decision: %+v", got)
	}
	if records, _, err := questions.book.ApplicationHistory(); err != nil || len(records) != 0 {
		t.Fatalf("a permitted upgrade made a question: %+v, %v", records, err)
	}
}

// Another OA component replaces a product host's declaration. The record
// refuses the carry because the declarer changed; the chain step carries the
// Allow between the two product hosts.
func TestAnotherOAComponentsReplaceKeepsTheProductHostAllow(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	f := newDeclarerFixture(t)
	t.Cleanup(f.r.close)
	if err := f.r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	presenter := f.program("OpenAbstractions Presenter.exe")
	if err := os.WriteFile(presenter, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The component table lists the Presenter beside the Panel for this host.
	lists := standingListsDeclarer
	t.Cleanup(func() { standingListsDeclarer = lists })
	standingListsDeclarer = func(program, name, component string) bool {
		return lists(program, name, component) || name == "example-image" && component == "oa:presenter"
	}
	bindFixtureHostRights(t, f.p, f.r)
	d := setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir())
	d.Contracts, d.Resources, d.Models = []string{inference.Contract}, []string{"profile:chat"}, []string{"fixture-chat"}
	f.declare(t, f.program("Abstraction Panel.exe"), d)
	product := func() string {
		t.Helper()
		standing, file := f.listed(t, "example-image")
		binding, known := f.p.hostBindings.currentHostBinding("example-image")
		if standing != wire.ProductStandingProduct || !known || binding == "" || binding != file.bindingID() {
			t.Fatalf("model host standing %v, binding %q, known %t", standing, binding, known)
		}
		return binding
	}
	before := product()
	subject := rwire.Subject{Account: f.r.owner, Program: f.program("openabstractions.exe")}
	resource := inference.ResourceHost("example-image")
	rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
	if err := f.r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: f.r.self(), Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	d.Arguments = append(d.Arguments, "--idle", "10m")
	f.declare(t, presenter, d)
	if after := product(); after == before {
		t.Fatal("the replacement did not change the binding")
	}
	if got := f.r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the Allow after another component's replace: %+v", got)
	}
}

func TestRuntimeFailedHostRebindLeavesPriorAllowInert(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	questions, err := composeOpenAsks(t, options, r, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	var rebindErrors []error
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
		report: func(err error) { rebindErrors = append(rebindErrors, err) }}
	bindFixtureHostRights(t, p, r)
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: "trial-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	declarer := r.self()
	first := p.add(revision, newHostFile(entry, declarer.Program))
	if first.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("fixture declaration: %+v", first)
	}
	before, known := p.hostBindings.currentHostBinding(entry.Name)
	if !known || before == "" {
		t.Fatal("current fixture binding unavailable")
	}
	resource := inference.ResourceHost(entry.Name)
	subject := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "requester.exe")}
	rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
	if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: declarer, Why: providerAddWhy}); err != nil {
		t.Fatal(err)
	}
	if got := r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("original fixture binding: %+v", got)
	}
	held := r.path + ".saved"
	if err := os.Rename(r.path, held); err != nil {
		t.Fatal(err)
	}
	entry.Base = "https://replacement.fixture.invalid"
	replacement := p.replace(first.Revision, newHostFile(entry, declarer.Program))
	if err := os.Rename(held, r.path); err != nil {
		t.Fatal(err)
	}
	if replacement.Outcome != wire.DeclarationEditOutcomeApplied || len(rebindErrors) != 1 {
		t.Fatalf("expected a registered replacement and a separate Rights failure: %+v, %v", replacement, rebindErrors)
	}
	if after, known := p.hostBindings.currentHostBinding(entry.Name); !known || after == "" || after == before {
		t.Fatalf("replacement binding %q, known %t", after, known)
	}
	if found := r.policy.ReadRule(subject, action, resource); found.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("the prior policy rule should still be stored: %+v", found)
	}
	if got := r.decideAsking(ctx, subject, action, resource); got.Outcome != rwire.DecisionOutcomeNotGranted {
		t.Fatalf("replacement inherited a permit after failed rebind: %+v", got)
	}
	records, _, err := questions.book.ApplicationHistory()
	if err != nil || len(records) != 1 {
		t.Fatalf("expected a fresh Complete question for the replacement: %+v, %v", records, err)
	}
}

func TestInferenceCompleteUsesTheSelectedRuntimeBinding(t *testing.T) {
	for _, mode := range []string{"ordinary", "mediated", "stale selection", "rebound at final admission"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			const name, model, action = "fixture-host", "fixture-model", inference.ActionComplete
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			options, _ := isolatedRuntime(t)
			questions, err := composeOpenAsks(t, options, r, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			var sends atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/models" {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(`{"data":[{"id":"fixture-model"}]}`))
					return
				}
				sends.Add(1)
				if req.Method != http.MethodPost || req.URL.Path != "/chat/completions" {
					t.Error("unexpected request reached the inert inference fixture")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				answerCheckedStartFixture(t, w, req, "chat1")
			}))
			defer upstream.Close()
			registry := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
				supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Error(err) }}
			bindFixtureHostRights(t, registry, r)
			questions.useTierFacts(registry.hostRouterHosts, registry.managedHost, nil)
			_, revision, err := registry.read()
			if err != nil {
				t.Fatal(err)
			}
			entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: upstream.URL}
			declarer := r.self()
			first := registry.add(revision, newHostFile(entry, declarer.Program))
			if first.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("add fixture declaration: %+v", first)
			}
			hosts := registry.hostRouterHosts()
			if len(hosts) != 1 || hosts[0].BindingID == "" {
				t.Fatalf("fixture did not publish its router binding: %v", hosts)
			}
			selected := hosts[0]
			resource := inference.ResourceHost(name)
			subject := rwire.Subject{Account: r.owner, Program: standingProgram(t, t.TempDir())}
			caller := inference.Subject{Account: subject.Account, Program: subject.Program}
			rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
			if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: declarer, Why: providerAddWhy}); err != nil {
				t.Fatal(err)
			}
			replace := func() {
				t.Helper()
				entry.Base = upstream.URL + "/replacement"
				after := registry.replace(first.Revision, newHostFile(entry, declarer.Program))
				binding, known := registry.hostBindings.currentHostBinding(name)
				if after.Outcome != wire.DeclarationEditOutcomeApplied || !known || binding == "" || binding == selected.BindingID {
					t.Fatalf("fixture replacement was not published: %+v, %q, %t", after, binding, known)
				}
				if got := r.policy.Decide(subject, action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
					t.Fatalf("unselected Rights decision did not follow the carried permit: %+v", got)
				}
			}
			if mode == "stale selection" {
				replace()
			}
			routes := router.NewWithHTTPClient(upstream.Client(), selected)
			routes.Survey()
			credentials := &runtimeCredentials{runtimeRights: r}
			type startKey struct{}
			requestChecks := 0
			records := make(chan inference.Record, 1)
			p, err := inference.New(inference.Config{Router: routes, HTTP: upstream.Client(), Decide: credentials.decideInference,
				Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
					t.Error("the fixture unexpectedly applied a credential")
					return nil, "unavailable"
				},
				Standing: func(ctx context.Context, s inference.Subject, host, credential string) (string, error) {
					if ctx.Value(startKey{}) != nil {
						requestChecks++
						if requestChecks == 2 && mode == "rebound at final admission" {
							replace()
						}
					}
					return credentials.standingInference(ctx, s, host, credential)
				},
				Record: func(rec inference.Record) { records <- rec },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			defer recheckInferenceOnChange(r, p)()
			call := context.WithValue(ctx, startKey{}, true)
			if mode == "mediated" {
				call = inference.WithExecutionBinding(call, inference.ExecutionBinding{Host: name, BindingID: selected.BindingID})
			}
			got := checkedStartFixture(p, call, caller, "chat1", model, "", "", "")
			if mode == "stale selection" || mode == "rebound at final admission" {
				if got.Outcome != iwire.StartOutcomeNotPermitted || got.Reason != "rights:not_granted" || got.Operation != "" || sends.Load() != 0 {
					t.Fatalf("obsolete selection reached admission: %+v, sends %d", got, sends.Load())
				}
				if mode == "rebound at final admission" && requestChecks != 2 {
					t.Fatalf("replacement missed the final decision: %d checks", requestChecks)
				}
			} else {
				if got.Outcome != iwire.StartOutcomeAccepted || got.Operation == "" {
					t.Fatalf("current selection refused: %+v", got)
				}
				select {
				case rec := <-records:
					if rec.Outcome != "completed" || sends.Load() != 1 {
						t.Fatalf("the permitted selection did not complete: %q, sends %d", rec.Outcome, sends.Load())
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			history, _, err := questions.book.ApplicationHistory()
			if err != nil || len(history) != 0 {
				t.Fatalf("Complete question history: %d, want 0, %v", len(history), err)
			}
		})
	}
}

type hostCarryAudit struct {
	rights.AuditLog
	before func()
}

func (a *hostCarryAudit) Append(ctx context.Context, head *rights.AuditHead, state string, changes []rights.AuditChange) (rights.AuditHead, error) {
	if a.before != nil {
		before := a.before
		a.before = nil
		before()
	}
	return a.AuditLog.Append(ctx, head, state, changes)
}

func TestHostPermissionAdoptionHasTheExactRegistryPublication(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, directory, _ := registry3LegacyFixture(t)
	subject := r.self()
	for _, name := range []string{"existing", "absent"} {
		if err := r.policy.Set(subject, action, inference.ResourceHost(name), true); err != nil {
			t.Fatal(err)
		}
	}
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	p.hostBindings = &runtimeHostBindings{rights: r}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	directory.hostBindingOwner.Store(p)
	displaced := p.startHostBindingEdit()
	if displaced == nil {
		t.Fatal("the Registry did not admit its existing edit")
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(r.path); err != nil || !bytes.Equal(raw, after) {
		t.Fatalf("adoption displaced a previously admitted edit: %v", err)
	}
	// An interrupted allocation can leave an empty lock to reclaim. A repair
	// during the observation requires a new snapshot, then adoption can finish.
	orphan := filepath.Join(directory.v3.dir, strings.Repeat("a", 48)+".json.lock")
	if err := os.WriteFile(orphan, nil, 0600); err != nil {
		t.Fatal(err)
	}

	var inSave bool
	r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
		inSave = true
		// An add from another caller waits for the adoption; its caller's
		// deadline ends while it waits, and the add answers unavailable.
		entry := iwire.HostEntry{Name: "later", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
		waiting := make(chan struct{})
		signal := sync.OnceFunc(func() { close(waiting) })
		p.hostBindings.adoptionWaits.Store(&signal)
		addCtx, cancelAdd := context.WithCancel(ctx)
		added := make(chan wire.DeclarationChange, 1)
		go func() { added <- p.addAdmitted(addCtx, revision, newHostFile(entry, declaredByOperator), nil) }()
		select {
		case out := <-added:
			t.Errorf("an add answered during adoption without waiting: %+v", out)
		case <-waiting:
		}
		p.hostBindings.adoptionWaits.Store(nil)
		cancelAdd()
		if out := <-added; out.Outcome != wire.DeclarationEditOutcomeUnavailable {
			t.Errorf("declaration entered during adoption: %+v", out)
		}
		if !directory.lock(ctx) {
			t.Error("could not enter the fixture's Registry owner")
			return
		}
		defer directory.unlock()
		if err := directory.withRegistrationStorageLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
			t.Error("canonical mutation reached storage during adoption")
			return nil
		}); !errors.Is(err, errHostAdoptionActive) {
			t.Errorf("canonical mutation during adoption: %v", err)
		}
	}}
	displaced(ctx)
	if !inSave {
		t.Fatal("the migration did not reach its actual Rights save")
	}
	if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the settled read did not reclaim the interrupted lock: %v", err)
	}
	if binding, known := p.hostBindings.currentHostBinding("existing"); !known || binding == "" {
		t.Fatalf("the settled snapshot supplied %q, %t", binding, known)
	}
	if binding, known := p.hostBindings.currentHostBinding("later"); !known || binding != "" {
		t.Fatalf("a refused declaration entered the snapshot: %q, %t", binding, known)
	}
	if got := r.policy.Decide(subject, action, inference.ResourceHost("existing")); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the adopted permission did not use the verified binding: %+v", got)
	}
}

func TestHostPermissionAdoptionGuardsRegistryReadRepairs(t *testing.T) {
	for _, kind := range []string{"legacy set-aside", "canonical set-aside", "canonical restore", "canonical reclaim"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			const action = inference.ActionComplete
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			p, d, _ := registry3LegacyFixture(t)
			entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
			registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
			if err := r.policy.Set(r.self(), action, inference.ResourceHost(entry.Name), true); err != nil {
				t.Fatal(err)
			}
			p.hostBindings = &runtimeHostBindings{rights: r}
			r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
			d.hostBindingOwner.Store(p)
			inSave := false
			r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
				inSave = true
				if !d.lock(ctx) {
					t.Error("could not enter the test's Registry owner")
					return
				}
				defer d.unlock()
				cleanRead := false
				if err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
					cleanRead = true
					return nil
				}); err != nil || !cleanRead {
					t.Errorf("the checked clean read was not admitted: %v", err)
				}
				path := filepath.Join(d.v3.dir, "index.json")
				data := []byte("incomplete fixture record")
				switch kind {
				case "legacy set-aside":
					path = filepath.Join(d.dir, "descriptors.json")
				case "canonical restore":
					data = []byte(`{"version":1,"entries":{},"programs":[],"removals":[],"revision":"` + strings.Repeat("a", 48) + `"}`)
					item, err := setAsideItem(setAsideFolder(d.v3.dir), setAsideMeta{Kind: "store", Name: "fixture"}, map[string][]byte{"index.json": data}, nil)
					if err != nil {
						t.Error(err)
						return
					}
					path = filepath.Join(item, "index.json")
					d.v3.restorePending = true
				case "canonical reclaim":
					path = filepath.Join(d.v3.dir, strings.Repeat("b", 48)+".json.lock")
					data = nil
				}
				if kind != "canonical restore" {
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Error(err)
						return
					}
				}
				d.v3.readStamp = ""
				if err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
					t.Error("a read requiring a write reached its callback")
					return nil
				}); !errors.Is(err, errHostAdoptionActive) {
					t.Errorf("nominal read requiring repair: %v", err)
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
					t.Errorf("the refused read altered its fixture bytes: %v", err)
				}
				if kind == "canonical restore" && !d.v3.restorePending {
					t.Error("the refused read consumed the next restore attempt")
				}
			}}
			if err := p.reconcileHostBindings(ctx, true); err != nil || !inSave {
				t.Fatalf("did not exercise the actual adoption save: reached %t, %v", inSave, err)
			}
		})
	}
}

func TestHostPermissionAdoptionResumesAfterStandaloneRegistryRestore(t *testing.T) {
	// The bounded fixture covers the durable restore and the deferred policy save.
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	resource := inference.ResourceHost(entry.Name)
	if err := r.policy.Set(r.self(), action, resource, true); err != nil {
		t.Fatal(err)
	}
	p.hostBindings = &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	d.hostBindingOwner.Store(p)
	data := []byte(`{"version":1,"entries":{},"programs":[],"removals":[],"revision":"` + strings.Repeat("a", 48) + `"}`)
	if _, err := setAsideItem(setAsideFolder(d.v3.dir), setAsideMeta{Kind: "store", Name: "fixture"}, map[string][]byte{"index.json": data}, nil); err != nil {
		t.Fatal(err)
	}
	restoring, releaseRestore := make(chan struct{}), make(chan struct{})
	d.v3.restorePending, d.v3.readStamp = true, ""
	d.v3.note = func(_, _, _ string, restored bool) {
		if restored {
			close(restoring)
			select {
			case <-releaseRestore:
			case <-ctx.Done():
			}
		}
	}
	var saved atomic.Bool
	r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
		saved.Store(true)
		if d.mu.TryLock() {
			d.unlock()
		} else {
			t.Error("adoption reached Rights during the Registry restore")
		}
	}}
	repairDone := make(chan error, 1)
	go func() {
		if !d.lock(ctx) {
			repairDone <- ctx.Err()
			return
		}
		err := d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error { return nil })
		d.unlock()
		repairDone <- err
	}()
	select {
	case <-restoring:
	case err := <-repairDone:
		t.Fatalf("Registry read stopped before restoring: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	if saved.Load() {
		t.Fatal("adoption ran before the active Registry restore finished")
	}
	select {
	case <-p.hostBindings.startedView:
		t.Fatal("startup published while the Registry restore was active")
	default:
	}
	close(releaseRestore)
	select {
	case err := <-repairDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case <-p.hostBindings.startedView:
	case <-ctx.Done():
		t.Fatal("startup did not retry after the Registry restore released its reservation")
	}
	if binding, known := p.hostBindings.currentHostBinding(entry.Name); !saved.Load() || !known || binding == "" {
		t.Fatalf("the resumed startup did not publish the adopted host: save %t, %q, %t", saved.Load(), binding, known)
	}
	if got := r.policy.Decide(r.self(), action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the saved permission did not use the checked startup binding: %+v", got)
	}
}

func TestHostPermissionAdoptionRetriesAnAlreadyDrainedRegistryWrite(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	resource := inference.ResourceHost(entry.Name)
	if err := r.policy.Set(r.self(), action, resource, true); err != nil {
		t.Fatal(err)
	}
	p.hostBindings = &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	d.hostBindingOwner.Store(p)
	var observations, drained atomic.Int32
	p.registrationDirectory = func() *applicationDirectory {
		var err error
		switch observations.Add(1) {
		case 1, 3:
			err = p.disable(entry.Name)
		case 2, 4:
			err = p.enable(entry.Name)
		default:
			return d
		}
		if pending := p.hostBindings.current.Load(); err != nil || pending.pending != 0 || pending.pendingDone != nil {
			t.Errorf("the observed Registry write did not finish in place: %v", err)
			return d
		}
		drained.Add(1)
		return d
	}
	var saves atomic.Int32
	r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
		saves.Add(1)
		if observations.Load() < 5 {
			t.Error("adoption used a displaced Registry observation")
		}
	}}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.hostBindings.startedView:
	case <-ctx.Done():
		t.Fatal("startup did not retry after the Registry writes drained")
	}
	if binding, known := p.hostBindings.currentHostBinding(entry.Name); drained.Load() != 4 || saves.Load() != 1 || !known || binding == "" {
		t.Fatalf("startup did not adopt the freshly observed host: writes %d, saves %d, %q, %t", drained.Load(), saves.Load(), binding, known)
	}
	if got := r.policy.Decide(r.self(), action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the fresh host did not retain the adopted permission: %+v", got)
	}
}

func TestHostPermissionAdoptionRetriesTheFirstViableRefresh(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, d, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
	resource := inference.ResourceHost(entry.Name)
	if err := r.policy.Set(r.self(), action, resource, true); err != nil {
		t.Fatal(err)
	}
	p.hostBindings = &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	d.hostBindingOwner.Store(p)
	// A set-aside folder that cannot be read holds what nobody can tell.
	item := setAsideFolder(d.v3.dir)
	if err := os.WriteFile(item, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(ctx, true); err == nil || !d.v3.holds.incomplete {
		t.Fatalf("startup did not refuse the incomplete Registry observation: %v", err)
	}
	select {
	case <-p.hostBindings.startedView:
		t.Fatal("startup published the incomplete Registry view")
	default:
	}
	if err := os.Remove(item); err != nil {
		t.Fatal(err)
	}
	var observations, saves atomic.Int32
	orphans := []string{
		filepath.Join(d.v3.dir, strings.Repeat("a", 48)+".json.lock"),
		filepath.Join(d.v3.dir, strings.Repeat("b", 48)+".json.lock"),
	}
	retryEntered, releaseRetry := make(chan struct{}), make(chan struct{})
	p.registrationDirectory = func() *applicationDirectory {
		i := observations.Add(1) - 1
		if i < int32(len(orphans)) {
			// These empty, unreferenced lock files exercise the real reclaim.
			if err := os.WriteFile(orphans[i], nil, 0600); err != nil {
				t.Error(err)
			}
		} else if i == int32(len(orphans)) {
			close(retryEntered)
			select {
			case <-releaseRetry:
			case <-ctx.Done():
			}
		}
		return d
	}
	r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() { saves.Add(1) }}
	refresh, cancelRefresh := context.WithCancel(ctx)
	finish := p.startHostBindingEdit()
	if finish == nil {
		cancelRefresh()
		t.Fatal("the normal checked refresh did not reserve the Registry")
	}
	finish(refresh)
	cancelRefresh()
	for _, orphan := range orphans {
		if _, err := os.Stat(orphan); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the normal observation left an interrupted allocation: %v", err)
		}
	}
	if pending := p.hostBindings.current.Load(); pending.pending != 0 || pending.pendingDone != nil || saves.Load() != 0 {
		t.Fatal("the displaced observation did not drain before the first save")
	}
	select {
	case <-retryEntered:
		close(releaseRetry)
	case <-ctx.Done():
		t.Fatal("the first viable refresh did not hand off to startup")
	}
	select {
	case <-p.hostBindings.startedView:
	case <-ctx.Done():
		t.Fatal("startup did not publish after the normal refresh was canceled")
	}
	if binding, known := p.hostBindings.currentHostBinding(entry.Name); saves.Load() != 1 || !known || binding == "" {
		t.Fatalf("startup did not save the checked host once: saves %d, %q, %t", saves.Load(), binding, known)
	}
	if got := r.policy.Decide(r.self(), action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
		t.Fatalf("the checked startup host did not retain the adopted permission: %+v", got)
	}
}

func TestHostPermissionAdoptionOwnsTheFirstSaveWithRuntimeContext(t *testing.T) {
	for _, kind := range []string{"refresh caller canceled", "runtime canceled at save"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancelRuntime := context.WithCancel(t.Context())
			defer cancelRuntime()
			const action = inference.ActionComplete
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			p, d, _ := registry3LegacyFixture(t)
			entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
			registry3WriteLegacy(t, p.installation, newHostFile(entry, declaredByOperator))
			resource := inference.ResourceHost(entry.Name)
			if err := r.policy.Set(r.self(), action, resource, true); err != nil {
				t.Fatal(err)
			}
			p.hostBindings = &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
			r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
			d.hostBindingOwner.Store(p)
			// A set-aside folder that cannot be read holds what nobody can tell.
			item := setAsideFolder(d.v3.dir)
			if err := os.WriteFile(item, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := p.reconcileHostBindings(ctx, true); err == nil || !d.v3.holds.incomplete {
				t.Fatalf("expected incomplete startup Registry evidence: %v", err)
			}
			if err := os.Remove(item); err != nil {
				t.Fatal(err)
			}
			prior, err := os.ReadFile(r.path)
			if err != nil {
				t.Fatal(err)
			}
			refresh, cancelRefresh := context.WithCancel(t.Context())
			defer cancelRefresh()
			if kind == "refresh caller canceled" {
				cancelRefresh()
			}
			saveReached := false
			r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
				saveReached = true
				if kind == "runtime canceled at save" {
					cancelRuntime()
				}
			}}
			err = p.reconcileHostBindings(refresh, false)
			current, readErr := os.ReadFile(r.path)
			if readErr != nil || !saveReached {
				t.Fatalf("the later Registry refresh did not exercise the save: %t, %v, %v", saveReached, err, readErr)
			}
			if kind == "runtime canceled at save" {
				if !errors.Is(err, context.Canceled) || !bytes.Equal(prior, current) {
					t.Fatalf("runtime cancellation changed the saved policy: %v", err)
				}
				select {
				case <-p.hostBindings.startedView:
					t.Fatal("runtime cancellation qualified the first view")
				default:
				}
				return
			}
			if err != nil || bytes.Equal(prior, current) {
				t.Fatalf("the live runtime did not save its first view: %v", err)
			}
			select {
			case <-p.hostBindings.startedView:
			default:
				t.Fatal("the canceled refresh caller prevented the first publication")
			}
			if got := r.policy.Decide(r.self(), action, resource); got.Outcome != rwire.DecisionOutcomePermitted {
				t.Fatalf("the checked host did not retain the adopted permission: %+v", got)
			}
		})
	}
}

func TestHostBindingObservationCancelsBeforeRegistryRepair(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p, d, _ := registry3LegacyFixture(t)
	orphan := filepath.Join(d.v3.dir, strings.Repeat("a", 48)+".json.lock")
	if err := os.WriteFile(orphan, nil, 0600); err != nil {
		t.Fatal(err)
	}
	p.registrationDirectory = func() *applicationDirectory {
		cancel()
		return d
	}
	if _, err := p.hostBindingView(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled observation: %v", err)
	}
	if raw, err := os.ReadFile(orphan); err != nil || len(raw) != 0 {
		t.Fatalf("canceled observation repaired the Registry: %v", err)
	}
}

func TestStartupHostRefreshCancelsBeforeSupervisorRegistryRepair(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p, d, _ := registry3LegacyFixture(t)
	entry := iwire.HostEntry{Name: "existing", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	file := newHostFile(entry, declaredByOperator)
	registry3WriteLegacy(t, p.installation, file)
	p.supervisors[entry.Name] = &providerSupervisor{p: p, file: file}
	ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	o := &inferenceOperator{providers: p, router: router.New(), ceilings: ceilings, report: func(err error) { t.Error(err) }}
	orphan := filepath.Join(d.v3.dir, strings.Repeat("a", 48)+".json.lock")
	reads := 0
	ordinaryNotices := 0
	p.watchDeclarations(func() { ordinaryNotices++ })
	var refreshed error
	p.watchCheckedHosts(func(observerCtx context.Context, _ string) {
		p.registrationDirectory = func() *applicationDirectory {
			reads++
			// The ceiling and Host projections already read the Registry.
			// The next directory lookup enters the supervisor projection.
			if reads == 3 {
				if err := os.WriteFile(orphan, nil, 0600); err != nil {
					t.Error(err)
				}
				cancel()
			}
			return d
		}
		refreshed = o.refreshHostsContext(observerCtx, true)
	})
	p.notifyStartupHosts(ctx)
	if !errors.Is(refreshed, context.Canceled) || reads != 3 || len(o.router.Hosts()) != 0 {
		t.Fatalf("canceled checked supervisor projection: reads %d, refresh %v", reads, refreshed)
	}
	if raw, err := os.ReadFile(orphan); err != nil || len(raw) != 0 {
		t.Fatalf("canceled supervisor projection repaired the Registry: %v", err)
	}
	if ordinaryNotices != 0 {
		t.Fatal("an ephemeral startup loss ran a declaration sweep")
	}
}

func TestHostPermissionAdoptionRefreshesAfterApplicationOfferLoss(t *testing.T) {
	ctx := t.Context()
	const action = inference.ActionComplete
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{action}, nil); err != nil {
		t.Fatal(err)
	}
	p, directory, _ := registry3LegacyFixture(t)
	subject := r.self()
	const name = "comfyui"
	resource := inference.ResourceHost(name)
	if err := r.policy.Set(subject, action, resource, true); err != nil {
		t.Fatal(err)
	}
	connection := make(chan struct{})
	h := &applicationLocalHost{owner: keptEngineApplication{name: name}, directory: directory,
		connection: connection, retired: make(chan struct{}), file: newHostFile(iwire.HostEntry{
			Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid",
		}, declaredByOperator)}
	directory.localEngineHosts.replace(h)
	ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	routes := router.New()
	o := &inferenceOperator{providers: p, router: routes, ceilings: ceilings, report: func(err error) { t.Error(err) }}
	p.hostBindings = &runtimeHostBindings{rights: r, router: routes, startedView: make(chan struct{})}
	r.policy.CurrentHostBinding = p.hostBindings.currentHostBinding
	directory.hostBindingOwner.Store(p)
	refreshes := 0
	p.watchCheckedHosts(func(observerCtx context.Context, _ string) {
		refreshes++
		if observerCtx != ctx {
			t.Error("the deferred observer did not inherit startup's runtime context")
		}
		if err := o.refreshHostsContext(observerCtx, true); err != nil {
			t.Errorf("the checked declaration refresh failed: %v", err)
		}
	})
	var inSave bool
	r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
		inSave = true
		close(connection)
		h.watch(ctx, nil, func() { p.notify("test notify") })
		if h.live() || directory.localEngineHosts.current(name) != nil || refreshes != 0 {
			t.Error("physical loss did not finish before deferred declaration refresh")
		}
		if _, known := p.hostBindings.currentHostBinding(name); known {
			t.Error("the publication became known while adoption still owned it")
		}
	}}
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !inSave || refreshes != 1 || len(routes.Hosts()) != 0 {
		t.Fatalf("expected one checked refresh of the withdrawn offer: save %t, refreshes %d", inSave, refreshes)
	}
	if binding, known := p.hostBindings.currentHostBinding(name); !known || binding != "" {
		t.Fatalf("the withdrawn host remained published: %q, %t", binding, known)
	}
	if got := r.policy.Decide(subject, action, resource); got.Outcome == rwire.DecisionOutcomePermitted {
		t.Fatalf("the withdrawn host still had a serving permit: %+v", got)
	}
	select {
	case <-p.hostBindings.startedView:
	default:
		t.Fatal("the checked replacement view did not release startup")
	}
}

func TestHostCarryKeepsItsCommittedBindingWhenPublicationMoves(t *testing.T) {
	testHostCarryWithDelayedPublication(t, true)
}

func TestHostCarryAsksAgainAfterUnpublishedAuthorityChanges(t *testing.T) {
	testHostCarryWithDelayedPublication(t, false)
}

func testHostCarryWithDelayedPublication(t *testing.T, firstCarryCommitted bool) {
	t.Helper()
	ctx := t.Context()
	r := testRights(t, t.TempDir())
	t.Cleanup(r.close)
	if err := r.install([]string{inference.ActionComplete}, nil); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Error(err) }}
	bindFixtureHostRights(t, p, r)
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	entry := iwire.HostEntry{Name: "carry-fixture", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://first.fixture.invalid"}
	declarer := r.self()
	first := p.add(revision, newHostFile(entry, declarer.Program))
	if first.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("initial declaration: %+v", first)
	}
	resource := inference.ResourceHost(entry.Name)
	rule := rwire.PolicyRule{Subject: declarer, Action: inference.ActionComplete, Resource: resource, Permit: true}
	if err := r.ensureAutomaticPermissions(ctx, []rwire.PolicyRule{rule}, rights.RuleEdit{By: declarer}); err != nil {
		t.Fatal(err)
	}
	var finish func(context.Context)
	secondDeclarer := declarer.Program
	if firstCarryCommitted {
		r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() { finish = p.startHostBindingEdit() }}
	} else {
		finish = p.startHostBindingEdit()
		secondDeclarer = filepath.Join(t.TempDir(), "other-declarer.exe")
	}
	entry.Base = "https://second.fixture.invalid"
	second := p.replace(first.Revision, newHostFile(entry, secondDeclarer))
	if second.Outcome != wire.DeclarationEditOutcomeApplied || finish == nil {
		t.Fatalf("displaced publication: %+v", second)
	}
	if _, known := p.hostBindings.currentHostBinding(entry.Name); known {
		t.Fatal("an in-flight publication supplied a binding")
	}
	entry.Base = "https://third.fixture.invalid"
	third := p.replace(second.Revision, newHostFile(entry, declarer.Program))
	finish(ctx)
	if third.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("final declaration: %+v", third)
	}
	want := rwire.DecisionOutcomeNotGranted
	if firstCarryCommitted {
		want = rwire.DecisionOutcomePermitted
	}
	if got := r.policy.Decide(declarer, inference.ActionComplete, resource); got.Outcome != want {
		t.Fatalf("final declaration decision: %+v, want %s", got, want)
	}
}

func TestHostRemovalOrdersRightsBeforeProviderMutation(t *testing.T) {
	for _, mode := range []string{"commit", "provider refuses", "marker unavailable"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			const action = inference.ActionComplete
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			var activity []logstore.Record
			r.useLogs(remoteTestSink(func(row logstore.Record) error {
				activity = append(activity, row)
				return nil
			}))
			p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
				supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
			bindFixtureHostRights(t, p, r)
			const name = "retirement-fixture"
			entry := iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
			_, revision, err := p.read()
			if err != nil {
				t.Fatal(err)
			}
			added := p.add(revision, newHostFile(entry, r.self().Program))
			if added.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("fixture declaration: %+v", added)
			}
			subject := rwire.Subject{Account: r.owner, Program: filepath.Join(t.TempDir(), "requester.exe")}
			resource := inference.ResourceHost(name)
			rule := rwire.PolicyRule{Subject: subject, Action: action, Resource: resource, Permit: true}
			const question = "61616161616161616161616161616161"
			reply, err := r.policy.ApplyFirstUseAllow(ctx, r.policy.ReadRule(subject, action, resource).Revision, []rwire.PolicyRule{rule},
				rights.RuleEdit{By: r.self(), Permit: &rule.Permit, Exact: true}, question, []string{question}, ctx.Err)
			if err != nil || reply.Outcome != rwire.PolicyEditOutcomeApplied {
				t.Fatalf("first-use fixture Allow: %+v, %v", reply, err)
			}
			if mode == "marker unavailable" {
				saved := r.marker + ".held"
				if err := os.Rename(r.marker, saved); err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := os.Rename(saved, r.marker); err != nil {
						t.Error(err)
					}
				}()
			}
			mutations := 0
			result := p.removeWith(added.Revision, name, func(path string, observed []byte, next any) error {
				mutations++
				if got := r.policy.ReadRule(subject, action, resource); got.Outcome != rwire.RuleReadOutcomeUnknown {
					t.Errorf("mutation saw the old saved Allow: %+v", got)
				}
				if _, known := p.hostBindings.currentHostBinding(name); known || len(activity) != 0 {
					t.Error("mutation crossed the publication or Activity boundary")
				}
				if mode == "provider refuses" {
					return context.Canceled
				}
				return providerMutator(ctx, nil)(path, observed, next)
			})
			_, statErr := os.Stat(filepath.Join(p.dir, name+".json"))
			decision := r.policy.Decide(subject, action, resource)
			switch mode {
			case "commit":
				if result.Outcome != wire.DeclarationEditOutcomeApplied || mutations != 1 || !os.IsNotExist(statErr) ||
					decision.Outcome != rwire.DecisionOutcomeNotGranted || len(activity) != 1 || activity[0].Attrs["undo"] != "" {
					t.Fatalf("committed removal: %+v, mutations %d, file %v, decision %+v, Activity %+v", result, mutations, statErr, decision, activity)
				}
			case "provider refuses":
				if result.Outcome != wire.DeclarationEditOutcomeUnavailable || mutations != 1 || statErr != nil ||
					decision.Outcome != rwire.DecisionOutcomeNotGranted || len(activity) != 0 {
					t.Fatalf("refused removal: %+v, mutations %d, file %v, decision %+v, Activity %+v", result, mutations, statErr, decision, activity)
				}
			case "marker unavailable":
				if result.Outcome != wire.DeclarationEditOutcomeUnavailable || mutations != 0 || statErr != nil ||
					decision.Outcome != rwire.DecisionOutcomePermitted || len(activity) != 0 {
					t.Fatalf("unconfirmed retirement: %+v, mutations %d, file %v, decision %+v, Activity %+v", result, mutations, statErr, decision, activity)
				}
			}
			if completed, err := r.policy.AppliedFirstUseAllow(question); err != nil || !completed {
				t.Fatalf("retained answer: %t, %v", completed, err)
			}
		})
	}
}

func TestHostRemovalDropsDeclarationBudget(t *testing.T) {
	for _, viaRegistry := range []bool{false, true} {
		name := "operator"
		if viaRegistry {
			name = "registry"
		}
		t.Run(name, func(t *testing.T) {
			r := testRights(t, t.TempDir())
			if err := r.install([]string{ActionProviderManage, inference.ActionHostManage, inference.ActionComplete, credentials.ActionApply},
				[]installationRule{{ActionProviderManage, credentials.ResourceAccount}, {inference.ActionHostManage, credentials.ResourceAccount}}); err != nil {
				t.Fatal(err)
			}
			p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
				supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
				report: func(err error) { t.Errorf("provider: %v", err) }}
			bindFixtureHostRights(t, p, r)
			ceilings, err := inference.OpenCeilings(filepath.Join(t.TempDir(), "spend.json"), nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			o := &inferenceOperator{dir: t.TempDir(), credentials: &runtimeCredentials{runtimeRights: r}, providers: p,
				router: router.New(), ceilings: ceilings, report: func(err error) { t.Errorf("operator: %v", err) }}
			p.Watch(func() {
				if err := o.refreshHosts(t.Context()); err != nil {
					t.Error(err)
				}
			})
			registry := &runtimeRegistry{providers: p, operator: o}
			_, revision, err := p.read()
			if err != nil {
				t.Fatal(err)
			}
			// An owned unsupported wire has no outbound listing traffic.
			entry := iwire.HostEntry{Name: "fixture", Hosted: true, Kind: "fixture/test@1", Base: "https://fixture.invalid", Credential: "fixture-key", Ceiling: &iwire.CeilingLimit{TokensPerDay: 10}}
			caller := inference.Subject{Account: r.owner, Program: r.operators[0]}
			if viaRegistry {
				result := registry.Declare(context.Background(), caller, revision, hostDeclaration(entry).wire())
				if result.Outcome != wire.DeclarationEditOutcomeApplied {
					t.Fatalf("declare: %+v", result)
				}
				revision = result.Revision
			} else {
				result := o.AddHost(context.Background(), caller, revision, entry)
				if result.Outcome != iwire.EditOutcomeApplied {
					t.Fatalf("add: %+v", result)
				}
				revision = result.Revision
			}
			if err := ceilings.Add(entry.Credential, 10, 0); err != nil {
				t.Fatal(err)
			}
			if _, exceeded := ceilings.Exceeded(entry.Credential); !exceeded {
				t.Fatal("declared budget was not enforced")
			}
			if result := registry.Withdraw(context.Background(), caller, revision, entry.Name); result.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("withdraw: %+v", result)
			}
			if _, exceeded := ceilings.Exceeded(entry.Credential); exceeded {
				t.Fatal("removed declaration left its budget in force")
			}
			if _, tokens, _ := ceilings.Spend(entry.Credential); tokens != 10 {
				t.Fatalf("removing a budget lost spend: %d", tokens)
			}
		})
	}
}

func TestSharedCredentialKeepsEveryActiveDeclarationBudget(t *testing.T) {
	file := func(name string, tokens, images int64) providerFile {
		return newHostFile(iwire.HostEntry{Name: name, Hosted: true, Kind: "fixture/test@1", Base: "https://fixture.invalid", Credential: "shared",
			Ceiling: &iwire.CeilingLimit{TokensPerDay: tokens, ImagesPerDay: images}}, declaredByOperator)
	}
	first, second, disabled := file("first", 100, 0), file("second", 200, 5), file("disabled", 1, 1)
	disabled.Disabled = true
	for _, files := range [][]providerFile{{first, second, disabled}, {disabled, second, first}} {
		if got := declarationBudgets(files)["shared"]; got != (inference.Ceiling{TokensPerDay: 100, ImagesPerDay: 5}) {
			t.Fatalf("combined budget: %+v", got)
		}
	}
	if got := declarationBudgets([]providerFile{second})["shared"]; got != (inference.Ceiling{TokensPerDay: 200, ImagesPerDay: 5}) {
		t.Fatalf("remaining declaration: %+v", got)
	}
}

// Read the actual routes before the separate binding publication, in
// startup order. A fallback visible only to the router breaks this check.
func publishDeclarationRoutes(t *testing.T, p *runtimeProviders) error {
	t.Helper()
	hosts, err := routerHostsObserved(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	p.hostBindings.router.SetHosts(hosts...)
	return p.reconcileHostBindings(t.Context(), true)
}

func TestDamagedHigherDeclarationDoesNotAdoptLowerServer(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "repair", true: "restart"}[restart], func(t *testing.T) {
			r := testRights(t, t.TempDir())
			t.Cleanup(r.close)
			const action = inference.ActionComplete
			if err := r.install([]string{action}, nil); err != nil {
				t.Fatal(err)
			}
			p, _, _ := registry3LegacyFixture(t)
			for _, name := range []string{"future", "healthy"} {
				if err := r.policy.Set(r.self(), action, inference.ResourceHost(name), true); err != nil {
					t.Fatal(err)
				}
				registry3WriteLegacy(t, p.installation, newHostFile(iwire.HostEntry{Name: name, Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://" + name + ".fixture.invalid"}, declaredByOperator))
			}
			start := func() {
				b := &runtimeHostBindings{rights: r, router: router.New()}
				p.hostBindings = b
				r.policy.CurrentHostBinding = b.currentHostBinding
				r.policy.HostDamaged = b.hostDamaged
			}
			start()
			if err := os.WriteFile(filepath.Join(p.dir, "future.json"), []byte("{"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := publishDeclarationRoutes(t, p); !errors.Is(err, rights.ErrHostBindingUnavailable) {
				t.Fatalf("legacy hold: %v", err)
			}
			if hosts := p.hostBindings.router.Hosts(); len(hosts) != 1 || hosts[0].Name != "healthy" || !p.hostBindings.hostDamaged("future") {
				t.Fatalf("damage and routes disagree: %+v", hosts)
			}
			check := func(name string, want rwire.DecisionOutcome) {
				t.Helper()
				if got := r.policy.Decide(r.self(), action, inference.ResourceHost(name)); got.Outcome != want {
					t.Fatalf("%s: %+v, want %s", name, got, want)
				}
			}
			check("future", rwire.DecisionOutcomeUnavailable)
			check("healthy", rwire.DecisionOutcomeUnavailable)
			if restart {
				start()
			}
			registry3WriteLegacy(t, p.dir, newHostFile(iwire.HostEntry{Name: "future", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://other.fixture.invalid"}, declaredByOperator))
			if err := publishDeclarationRoutes(t, p); err != nil {
				t.Fatal(err)
			}
			check("future", rwire.DecisionOutcomeNotGranted)
			check("healthy", rwire.DecisionOutcomePermitted)
		})
	}
}

// A host added while the start adopts host permissions waits for the
// adoption and is applied after it, within its caller's time.
func TestHostAddWaitsForStartupAdoption(t *testing.T) {
	f := newOperatorAllowFixture(t, []string{inference.ActionComplete})
	r := f.a.rights
	t.Cleanup(r.close)
	p := &runtimeProviders{dir: t.TempDir(), disabledPath: filepath.Join(t.TempDir(), "disabled.json"),
		supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
		report: func(err error) { t.Log(err) }}
	bindFixtureHostRights(t, p, r)
	_, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	b := p.hostBindings
	published := b.current.Load()
	adopting := *published
	adopting.adopting = true
	b.swapCurrent(published, &adopting)
	waiting := make(chan struct{})
	signal := func() { close(waiting) }
	b.adoptionWaits.Store(&signal)
	entry := iwire.HostEntry{Name: "busy-start-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	added := make(chan wire.DeclarationChange, 1)
	go func() {
		change, _ := p.declareAdmitted(t.Context(), revision, newHostFile(entry, filepath.Join(t.TempDir(), "declarer.exe")), nil, false)
		added <- change
	}()
	select {
	case change := <-added:
		t.Fatalf("the add answered during the adoption: %+v", change)
	case <-waiting:
	}
	b.adoptionWaits.Store(nil)
	b.swapCurrent(b.current.Load(), published)
	if change := <-added; change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the add after the adoption: %+v", change)
	}
}
