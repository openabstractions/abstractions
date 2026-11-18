package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestProviderMediationKeepsNewestAppliedRead(t *testing.T) {
	if !statusTransportProvesProgram(t) || runtime.GOOS == "darwin" {
		t.Skip("mediated Program proof unavailable")
	}
	for _, mode := range []string{"replacement", "removal", "failed newer read"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			p, err := openFixtureProviders(t, t.TempDir(), false, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			p.adopted = true
			program, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			const name = "mediation-order"
			old := providerFile{Version: providerFileVersion, Generation: "first", Source: declarationSourceProduct,
				Declaration: providerDeclaration{Name: name, Program: program, Endpoint: name,
					Transport: transportNative, Contracts: []string{inference.Contract}, Activation: wire.ActivationOnDemand.String(),
					Arguments: []string{providerEndpointToken}, Models: []string{"owner/mediation-fixture"}}}
			projectProviderFiles(t, p, []providerFile{old})
			provider, err := inference.New(inference.Config{Router: router.New(),
				Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "forbidden", nil },
				Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
					return nil, "not_permitted"
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := provider.Close(); err != nil {
					t.Error(err)
				}
			})
			mediationErrors := make(chan error, 4)
			m, err := newProviderMediation(shortMediationEndpoint(t), provider, p, func(err error) { mediationErrors <- err }, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := m.Close(); err != nil {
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
				// Serve ends before Close: a Serve that starts after its caller
				// ended closes the host itself, and a Close first would leave
				// it refusing a host already closed.
				stopHost()
				if err := <-hostDone; err != nil {
					t.Error(err)
				}
				if err := host.Close(); err != nil {
					t.Error(err)
				}
			})
			server, err := mediationServerExpectation()
			if err != nil {
				t.Fatal(err)
			}
			resolver := resolution.NewVerifiedClient(options.endpoint, 0, server)
			changed := make(chan struct{}, 1)
			p.Watch(func() {
				select {
				case changed <- struct{}{}:
				default:
				}
			})
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			var first, overflow atomic.Bool
			const added = "paired:older-valid-read"
			p.setPairedHosts(func() ([]*router.Host, error) {
				if first.CompareAndSwap(false, true) {
					close(entered)
					<-release
					if mode == "failed newer read" {
						return []*router.Host{{Name: "earlier-paired", BindingID: added}}, nil
					}
				}
				if overflow.Load() {
					hosts := make([]*router.Host, maxProviders+1)
					for i := range hosts {
						name := fmt.Sprintf("too-many-%d", i)
						hosts[i] = &router.Host{Name: name, BindingID: "paired:" + name}
					}
					return hosts, nil
				}
				return nil, nil
			})
			olderDone := make(chan struct{})
			go func() { p.notify("test event provider_mediation_order_test 2"); close(olderDone) }()
			defer func() {
				unblock()
				<-olderDone
			}()
			awaitPublicationTest(t, ctx, entered, "first mediation read")
			if mode == "failed newer read" {
				overflow.Store(true)
				p.notify("test event provider_mediation_order_test 3")
				overflow.Store(false)
				if err := awaitPublicationTest(t, ctx, mediationErrors, "rejected newer mediation read"); !strings.Contains(err.Error(), "at most") {
					t.Fatal(err)
				}
				unblock()
				awaitPublicationTest(t, ctx, olderDone, "ordinary older mediation update")
				m.mu.Lock()
				accepted := m.routes[added]
				m.mu.Unlock()
				if accepted == nil || accepted.endpoint != mediatedProviderEndpoint(m.base, added) {
					t.Fatal("the failed newer read discarded a successful older update")
				}
				return
			}

			var wanted string
			if mode == "replacement" {
				next := old
				next.Generation = "replacement"
				projectProviderFiles(t, p, []providerFile{next})
				wanted = next.bindingID()
			} else {
				projectProviderFiles(t, p, nil)
			}
			if err := m.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			expectedEndpoint := ""
			if wanted != "" {
				expectedEndpoint = mediatedProviderEndpoint(m.base, wanted)
			}
			request := wire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{inference.Contract}, Scope: wire.ScopeLocal}
			for {
				result, err := resolver.Resolve(ctx, request)
				if err != nil {
					t.Fatal(err)
				}
				if expectedEndpoint == "" && result.Reference == nil ||
					expectedEndpoint != "" && result.Status == wire.ResolutionStatusResolved && result.Reference != nil && result.Reference.Endpoint == expectedEndpoint {
					break
				}
				awaitPublicationTest(t, ctx, changed, "new binding reaching the resolver")
			}
			m.mu.Lock()
			newRoute := m.routes[wanted]
			m.mu.Unlock()
			unblock()
			awaitPublicationTest(t, ctx, olderDone, "stale mediation notification")
			m.mu.Lock()
			oldRoute, currentRoute := m.routes[old.bindingID()], m.routes[wanted]
			m.mu.Unlock()
			if oldRoute != nil || currentRoute != newRoute {
				t.Fatal("stale mediation work reopened the old binding or displaced its successor")
			}
			result, err := resolver.Resolve(ctx, request)
			if err != nil || expectedEndpoint == "" && result.Reference != nil ||
				expectedEndpoint != "" && (result.Status != wire.ResolutionStatusResolved || result.Reference == nil || result.Reference.Endpoint != expectedEndpoint) {
				t.Fatalf("resolver lost the newest binding after the older notification: %+v %v", result, err)
			}
		})
	}
}

func awaitPublicationTest[T any](t *testing.T, ctx context.Context, result <-chan T, stage string) T {
	t.Helper()
	select {
	case value := <-result:
		return value
	case <-ctx.Done():
		t.Fatalf("waiting for %s: %v", stage, ctx.Err())
		var value T
		return value
	}
}
