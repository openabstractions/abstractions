package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestFacadeResolverTracksLiveMediationGeneration(t *testing.T) {
	if !statusTransportProvesProgram(t) || runtime.GOOS == "darwin" {
		t.Skip("mediated Program proof unavailable")
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	process, err := identity.SelfProcess()
	if err != nil {
		t.Fatal(err)
	}
	image := testProgram(t)
	server := listen.ServerExpectation{Principal: principal, Program: image, Process: &process}
	program := filepath.Join(t.TempDir(), "inactive-provider.exe")
	if err := os.WriteFile(program, []byte("inert provider fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	const name = "facade-mediated-generation"
	declaration := providerFile{Version: providerFileVersion, Generation: "mediation-fixture-generation", Declaration: providerDeclaration{
		Name: name, Program: program, Endpoint: "fixture-inactive-provider", Transport: transportNative,
		Contracts: []string{inference.Contract}, Models: []string{"owner/fixture-model"}, Activation: wire.ActivationOnDemand.String(),
	}}
	p := &runtimeProviders{adopted: true, changes: make(chan struct{}), supervisors: map[string]*providerSupervisor{}}
	supervisor := newFixtureProviderSupervisor(t, p, declaration)
	p.supervisors[name] = supervisor
	if why := supervisor.unavailableReason(); why != "" {
		t.Fatal("inert fixture declaration refused", why)
	}

	provider, err := inference.New(inference.Config{Router: router.New(),
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "forbidden", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "not_permitted"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.Close() })
	base := shortMediationEndpoint(t)
	bindingID := declaration.bindingID()
	generationEndpoint := mediatedProviderEndpoint(base, bindingID)
	occupier, err := listen.ListenFramed(generationEndpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if occupier != nil {
			_ = occupier.Close()
		}
	}()
	mediation, err := newProviderMediation(base, provider, p, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mediation.Close(); err != nil {
			t.Error(err)
		}
	})
	options, _ := isolatedRuntime(t)
	configStore, configKey := isolatedConfigStore(options.stateDir)
	host, err := facaderuntime.Listen(facaderuntime.Options{
		Endpoint: options.endpoint, ConfigEndpoint: options.configEndpoint, LogEndpoint: options.logEndpoint,
		ConfigStore: configStore, ConfigUserKey: configKey, ConfigWithoutMachine: true, Sink: chat3CompositionSink{}, Providers: p,
	})
	if err != nil {
		t.Fatal(err)
	}
	hostCtx, stopHost := context.WithCancel(t.Context())
	hostDone := make(chan error, 1)
	go func() { hostDone <- host.Serve(hostCtx) }()
	t.Cleanup(func() {
		stopHost()
		if err := host.Close(); err != nil {
			t.Error(err)
		}
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
		if activated(supervisor) {
			t.Error("passive metadata checks activated the downstream process")
		}
	})
	resolver := resolution.NewVerifiedClient(options.endpoint, 0, server)
	resolve := func() wire.ResolveResult {
		t.Helper()
		result, err := resolver.Resolve(ctx, wire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{inference.Contract}, Scope: wire.ScopeLocal})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if blocked := resolve(); blocked.Status != wire.ResolutionStatusNotReady || blocked.Reference != nil {
		t.Fatalf("occupied generation endpoint was offered: %+v", blocked)
	}
	if err := occupier.Close(); err != nil {
		t.Fatal(err)
	}
	occupier = nil
	catalogueChanged := make(chan struct{}, 1)
	p.Watch(func() {
		select {
		case catalogueChanged <- struct{}{}:
		default:
		}
	})
	// Use the same provider notification path that the committed wake invokes.
	p.notify("test event provider_mediation_test 9")
	if starting := resolve(); starting.Status != wire.ResolutionStatusNotReady || starting.Reference != nil {
		t.Fatalf("reserved generation endpoint was offered before mediation started: %+v", starting)
	}
	if err := mediation.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	endpoint := listen.FrameClient{Endpoint: generationEndpoint, Server: &server, MaxFrame: 1 << 20}
	liveRoute := func() *providerMediationRoute {
		t.Helper()
		description, err := wire.NewEndpointClient(endpoint.WithContext(ctx)).Describe()
		if err != nil || description.Outcome != wire.DescriptionOutcomeDescribed || !slices.ContainsFunc(description.Services, func(service wire.ServiceState) bool {
			return service.Contract == inference.Contract && service.Readiness == wire.ServiceReadinessReady
		}) {
			t.Fatalf("exact generation did not answer authenticated Describe: %+v %v", description, err)
		}
		for {
			resolved := resolve()
			if resolved.Status == wire.ResolutionStatusResolved {
				if resolved.Reference == nil || resolved.Reference.Provider != name || resolved.Reference.Endpoint != generationEndpoint {
					t.Fatalf("resolver selected different provider generation: %+v", resolved)
				}
				break
			}
			select {
			case <-catalogueChanged:
			case <-ctx.Done():
				t.Fatalf("a live generation did not reach the real resolver: %+v", resolved)
			}
		}
		mediation.mu.Lock()
		route := mediation.routes[bindingID]
		mediation.mu.Unlock()
		if route == nil || route.endpoint != generationEndpoint {
			t.Fatal("described endpoint is absent from the exact mediation owner")
		}
		return route
	}
	route := liveRoute()
	if err := route.host.Close(); err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { mediation.workers.Wait(); close(stopped) }()
	select {
	case <-stopped:
	case <-ctx.Done():
		t.Fatal("the directly stopped mediation route did not exit")
	}
	if stopped := resolve(); stopped.Status == wire.ResolutionStatusResolved || stopped.Reference != nil {
		t.Fatalf("resolver still offers the stopped mediation generation: %+v", stopped)
	}
	p.notify("test event provider_mediation_test 10")
	if reopened := liveRoute(); reopened == route {
		t.Fatal("ordinary reconciliation reused the stopped listener")
	}
}

func TestProviderMediationClosesAfterLastRetainedOperationExpires(t *testing.T) {
	testProviderMediationRetainsOperations(t, "")
}

func TestMediationReadinessDoesNotRepublishARetainedRoute(t *testing.T) {
	for _, stage := range []string{"failed check wait", "successful check reply"} {
		t.Run(stage, func(t *testing.T) { testProviderMediationRetainsOperations(t, stage) })
	}
}

func testProviderMediationRetainsOperations(t *testing.T, readinessStage string) {
	t.Helper()
	if !statusTransportProvesProgram(t) || !identity.LoopbackCeiling().Bindable || runtime.GOOS == "darwin" {
		t.Skip("mediated and engine loopback Program proof required")
	}
	engine := startGatewayEngine(t)
	useGatewayProductRecord(t, engine.home)
	providers, err := openFixtureProviders(t, t.TempDir(), true, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	defer providers.Close()
	hosts := providers.hostRouterHosts()
	if len(hosts) != 1 || hosts[0].Base != engine.base || hosts[0].DeclaredBy != "lmstudio" || hosts[0].BindingID == "" {
		t.Fatalf("expected the verified fixture product's binding: %v", hosts)
	}
	route := hosts[0]
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	provider, err := inference.New(inference.Config{
		Router:    router.NewWithHTTPClient(runtimeEngineHTTPClient(providers, fixtureClientTimeout), route),
		LocalHTTP: providers.localInferenceHTTP,
		Retention: time.Second,
		Now:       func() time.Time { return time.Unix(0, clock.Load()) },
		Decide:    func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "not_permitted"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer provider.Close()
	endpoint := shortMediationEndpoint(t)
	host, err := inferenceservice.ListenMediated(endpoint, provider, inference.ExecutionThisComputer, inference.ExecutionBinding{Host: route.Name, BindingID: route.BindingID})
	if err != nil {
		t.Fatal(err)
	}
	mediated := &providerMediationRoute{endpoint: endpoint, host: host}
	m := &providerMediation{provider: provider, providers: providers, routes: map[string]*providerMediationRoute{route.BindingID: mediated}}
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	var checkCalls atomic.Int32
	var releaseReadiness func()
	waits, wait := readinessTestClock()
	entered, release := make(chan struct{}), make(chan struct{})
	if readinessStage != "" {
		m.readiness.beforeDescribe = func(context.Context, string) error {
			checkCalls.Add(1)
			if readinessStage == "failed check wait" {
				return errors.New("fixture endpoint temporarily unavailable")
			}
			return nil
		}
		m.readiness.wait = wait
		m.readiness.afterDescribe = func(ctx context.Context, _ string) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	if err := m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	switch readinessStage {
	case "failed check wait":
		step := awaitPublicationTest(t, ctx, waits, "route entering its retry wait")
		releaseReadiness = func() { close(step.tick) }
	case "successful check reply":
		awaitPublicationTest(t, ctx, entered, "real process-bound Describe reply")
		releaseReadiness = func() { close(release) }
	}
	calls, endCalls := testWaitContext(t, t.Context())
	t.Cleanup(endCalls)
	client := iwire.NewChatClient(listen.FrameClient{Endpoint: endpoint, Server: fixtureServer(endpoint), MaxFrame: 1 << 20}.WithContext(calls))
	request := iwire.Request{Model: "fixture-chat:1b", Messages: []iwire.Message{{Role: iwire.RoleUser, Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "retain"}}}}}
	admission, err := client.Start(request)
	if err != nil || admission.Outcome != iwire.StartOutcomeAccepted {
		t.Fatalf("Start %+v, %v", admission, err)
	}
	var page iwire.DeltaPage
	for !page.AtEnd {
		page, err = client.Observe(admission.Operation, page.Next, 256, 65536, 1000)
		if err != nil || page.Outcome != iwire.PageOutcomePage {
			t.Fatalf("Observe %+v, %v", page, err)
		}
	}
	if err := m.sync(); err != nil {
		t.Fatal(err)
	}
	if !provider.HasBindingOperations(route.BindingID) {
		t.Fatal("ended operation was not retained")
	}
	if releaseReadiness != nil {
		releaseReadiness()
		eventuallyInTest(t, "retired route readiness worker ending", func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			return !mediated.checking
		})
		m.mu.Lock()
		retired, ready := mediated.retired, mediated.ready
		m.mu.Unlock()
		if !retired || ready || checkCalls.Load() != 1 {
			t.Fatalf("retained route readiness: retired=%t ready=%t attempts=%d", retired, ready, checkCalls.Load())
		}
	}
	retained, err := client.Observe(admission.Operation, 0, 256, 65536, 0)
	if err == nil && retained.Outcome == iwire.PageOutcomeGap {
		// A reply read to its end keeps only its end.
		retained, err = client.Observe(admission.Operation, retained.Next, 256, 65536, 0)
	}
	if err != nil || retained.Outcome != iwire.PageOutcomePage || !retained.AtEnd {
		t.Fatalf("retired route lost the named operation: %+v %v", retained, err)
	}
	cancellation, err := client.Cancel(admission.Operation)
	if err != nil || cancellation.Outcome != iwire.CancelOutcomeEnded {
		t.Fatalf("retired route lost Cancel for the named operation: %+v %v", cancellation, err)
	}
	stale, err := client.Start(request)
	if err != nil || stale.Outcome != iwire.StartOutcomeNoHost {
		t.Fatalf("retained stale Start %+v, %v", stale, err)
	}
	if calls := engine.chats(t); calls != 1 {
		t.Fatalf("stale Start dispatched: %d calls", calls)
	}
	clock.Add(int64(2 * time.Second))
	eventuallyInTest(t, "last retained operation expiring", func() bool { return !provider.HasBindingOperations(route.BindingID) })
	eventuallyInTest(t, "expired retired listener closing", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.routes[route.BindingID] == nil
	})
	if _, err := client.Start(request); err == nil {
		t.Fatal("expired listener still accepted a call")
	}
	if calls := engine.chats(t); calls != 1 {
		t.Fatalf("expired stale Start dispatched: %d calls", calls)
	}
}
