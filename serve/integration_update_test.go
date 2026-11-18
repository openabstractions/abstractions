package main

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations/releases"
)

// comfyTable is a release table whose installed ComfyUI integration no
// longer works with core 0.9.1 and brings image@1.
var comfyTable = []releases.Release{
	{UpgradeCode: "{E850FD30-7D24-59C1-8625-AD2F515808B9}", App: "comfyui", Version: "0.8.1", MinCore: "0.8.1", CoreBelow: "0.9.1",
		Contracts: []string{"abstraction.inference/image@1"}},
	{UpgradeCode: "{E850FD30-7D24-59C1-8625-AD2F515808B9}", App: "comfyui", Version: "0.9.1", MinCore: "0.9.1",
		Contracts: []string{"abstraction.inference/image@1"}, Installable: true},
}

// withInstalledComfyUI answers the reader from comfyTable with installed as
// the release Windows Installer records.
func withInstalledComfyUI(t *testing.T, installed string) {
	saved := pendingIntegrationApps
	t.Cleanup(func() { pendingIntegrationApps = saved })
	pendingIntegrationApps = func(_ context.Context, _ releases.EnrolledFunc, serves func(string) bool) []string {
		return releases.WaitingFor(comfyTable, "0.9.1", serves, func(string) (string, string, bool, error) {
			return installed, "OpenAbstractions for ComfyUI", true, nil
		})
	}
}

func imageProviderFor(t *testing.T, p *runtimeProviders, routes *router.Router) *inference.Provider {
	provider, err := inference.New(inference.Config{Router: routes, AwaitIntegration: p.awaitIntegration,
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "allowed", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, ""
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.Close() })
	return provider
}

var updatePicture = iwire.ImageRequest{Model: "comfyui/flux", Mode: iwire.ImageModeGenerate, Prompt: "one light", Size: "auto", Count: 1}

func TestCallWaitsForIntegrationUpdateThenNamesIt(t *testing.T) {
	withInstalledComfyUI(t, "0.8.1")
	synctest.Test(t, func(t *testing.T) {
		p := &runtimeProviders{changes: make(chan struct{})}
		provider := imageProviderFor(t, p, router.New())
		started := time.Now()
		ctx, cancel := context.WithDeadline(t.Context(), started.Add(time.Minute))
		defer cancel()
		got := provider.StartImage(ctx, nativeEmbedCaller, updatePicture)
		if got.Outcome != iwire.StartOutcomeUnavailable || got.Reason != "integration_update:comfyui" {
			t.Fatalf("call to a pending integration's contract: %+v", got)
		}
		if time.Since(started) < time.Minute {
			t.Fatalf("the call answered after %v, before the caller's deadline", time.Since(started))
		}
	})
}

// comfyHost is the provider the updated integration registers.
func comfyHost(t *testing.T) *router.Host {
	host, err := router.NewNative("comfyui-image", "unused", listen.ServerExpectation{Principal: identity.User{Kind: "posix", UID: 1}, Program: "/provider"},
		[]string{"comfyui/flux"}, []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	return host
}

// selected reports whether the call got past host selection: its answer is
// neither the router's no-host word nor the integration's.
func selected(got iwire.Admission) bool {
	return !strings.HasPrefix(got.Reason, "router:") && !strings.HasPrefix(got.Reason, "integration_update:")
}

// The updated integration registers its provider while the call waits: the
// change ends the wait and the call selects the new host.
func TestProviderRegisteredDuringTheWaitIsSelected(t *testing.T) {
	withInstalledComfyUI(t, "0.8.1")
	synctest.Test(t, func(t *testing.T) {
		p := &runtimeProviders{changes: make(chan struct{})}
		routes := router.New()
		provider := imageProviderFor(t, p, routes)
		started := time.Now()
		ctx, cancel := context.WithDeadline(t.Context(), started.Add(time.Minute))
		defer cancel()
		done := make(chan iwire.Admission, 1)
		go func() { done <- provider.StartImage(ctx, nativeEmbedCaller, updatePicture) }()
		synctest.Wait()
		routes.SetHosts(comfyHost(t))
		p.mu.Lock()
		close(p.changes)
		p.changes = make(chan struct{})
		p.mu.Unlock()
		got := <-done
		if !selected(got) || time.Since(started) >= time.Minute {
			t.Fatalf("a provider registered during the wait was not selected: %+v after %v", got, time.Since(started))
		}
	})
}

// The router learns of the new provider in its own refresh, after the call
// has looked and with no provider change left to wake it: the router's
// renewal ends the wait and the call selects the new host.
func TestRouterRefreshDuringTheWaitIsSelected(t *testing.T) {
	withInstalledComfyUI(t, "0.8.1")
	synctest.Test(t, func(t *testing.T) {
		p := &runtimeProviders{changes: make(chan struct{})}
		routes := router.New()
		provider := imageProviderFor(t, p, routes)
		started := time.Now()
		ctx, cancel := context.WithDeadline(t.Context(), started.Add(time.Minute))
		defer cancel()
		done := make(chan iwire.Admission, 1)
		go func() { done <- provider.StartImage(ctx, nativeEmbedCaller, updatePicture) }()
		synctest.Wait()
		routes.SetHosts(comfyHost(t))
		got := <-done
		if !selected(got) || time.Since(started) >= time.Minute {
			t.Fatalf("a router refresh during the wait was not selected: %+v after %v", got, time.Since(started))
		}
	})
}

// The provider registers after the selection read the hosts and before the
// wait subscribes: the renewal taken before that read ends the wait at once.
func TestProviderRegisteredBeforeTheWatchIsSelected(t *testing.T) {
	routes := router.New()
	saved := pendingIntegrationApps
	t.Cleanup(func() { pendingIntegrationApps = saved })
	pendingIntegrationApps = func(_ context.Context, _ releases.EnrolledFunc, serves func(string) bool) []string {
		if len(routes.Hosts()) == 0 {
			routes.SetHosts(comfyHost(t))
		}
		return []string{"comfyui"}
	}
	synctest.Test(t, func(t *testing.T) {
		p := &runtimeProviders{changes: make(chan struct{})}
		provider := imageProviderFor(t, p, routes)
		started := time.Now()
		ctx, cancel := context.WithDeadline(t.Context(), started.Add(time.Minute))
		defer cancel()
		got := provider.StartImage(ctx, nativeEmbedCaller, updatePicture)
		if !selected(got) || time.Since(started) >= time.Minute {
			t.Fatalf("a provider registered before the watch was not selected: %+v after %v", got, time.Since(started))
		}
	})
}

func TestNoPendingIntegrationAnswersAsToday(t *testing.T) {
	withInstalledComfyUI(t, "0.9.1")
	p := &runtimeProviders{changes: make(chan struct{})}
	got := imageProviderFor(t, p, router.New()).StartImage(t.Context(), nativeEmbedCaller, updatePicture)
	if got.Outcome != iwire.StartOutcomeNoHost || strings.HasPrefix(got.Reason, "integration_update:") {
		t.Fatalf("a current integration changed today's answer: %+v", got)
	}
}

// An installed integration whose replacing release cannot be installed yet
// leaves no update to wait for: the call answers as today.
func TestUpdateThatCannotComeIsNotAwaited(t *testing.T) {
	saved := pendingIntegrationApps
	t.Cleanup(func() { pendingIntegrationApps = saved })
	pendingIntegrationApps = func(_ context.Context, _ releases.EnrolledFunc, serves func(string) bool) []string {
		return releases.WaitingFor(comfyTable[:1], "0.9.1", serves, func(string) (string, string, bool, error) {
			return "0.8.1", "OpenAbstractions for ComfyUI", true, nil
		})
	}
	p := &runtimeProviders{changes: make(chan struct{})}
	got := imageProviderFor(t, p, router.New()).StartImage(t.Context(), nativeEmbedCaller, updatePicture)
	if got.Outcome != iwire.StartOutcomeNoHost || strings.HasPrefix(got.Reason, "integration_update:") {
		t.Fatalf("an update no release brings: %+v", got)
	}
}
