//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/providerhost"
	router "github.com/openabstractions/abstraction-router/go"
)

// modelNames lists the names of hostName in one Models read of routes.
func modelNames(t *testing.T, routes *router.Router, hostName string) []string {
	t.Helper()
	families, _, err := routes.ModelsContext(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, family := range families {
		for _, alias := range family.Names {
			if alias.Host == hostName {
				out = append(out, alias.Name)
			}
		}
	}
	slices.Sort(out)
	return out
}

// A running live-models provider's change appears on the next Models read,
// with no read of the provider in between. A stopped on-demand provider is
// listed from its kept reading and is never asked or started.
func TestRunningProviderModelsReadWhenAsked(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("models-read-%d", os.Getpid()))
	if err := listen.CanEver(endpoint, listen.Program); err != nil {
		t.Skipf("this platform's endpoint cannot carry Program proof: %v", err)
	}
	// The runtime hands a started provider its leaf; this in-process provider
	// takes a test leaf that its own calls reach.
	doneLeaf, err := listen.UseTestRuntimeLeaf(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(doneLeaf)
	var mu sync.Mutex
	served := []string{"first-checkpoint"}
	inventory, err := router.NewImageEngine("kit-image", nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory.ReportInventory(func(context.Context) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(served), nil
	})
	store := t.TempDir()
	provider, err := providerhost.NewImage(providerhost.ImageConfig{Endpoint: endpoint, RuntimePrograms: []string{self}, Host: inventory,
		Engine: upstreamEngine{}, StoreRoot: store, RecordPath: store + `\uploads.json`})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan error, 1)
	go func() { serving <- provider.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-serving })

	var lists, stoppedLists, readiness atomic.Int32
	read := func(ctx context.Context, transport listen.FrameClient) ([]router.ServedModel, error) {
		lists.Add(1)
		return readLiveModels(ctx, transport)
	}
	expected := listen.ServerExpectation{Principal: principal, Program: self}
	running, err := router.NewNative("kit-image", endpoint, expected, nil, []string{router.ProfileImage}, router.WithLiveModels(read))
	if err != nil {
		t.Fatal(err)
	}
	stopped, err := router.NewNative("kit-stopped", listen.Endpoint(fmt.Sprintf("models-stopped-%d", os.Getpid())), expected, nil, []string{router.ProfileImage},
		router.WithLiveModels(func(context.Context, listen.FrameClient) ([]router.ServedModel, error) {
			stoppedLists.Add(1)
			return nil, fmt.Errorf("a stopped provider was asked for its models")
		}),
		router.WithLastReading([]router.ServedModel{{Modality: router.ProfileImage, Model: "kept-checkpoint"}}, func([]router.ServedModel) {}),
		router.WithSurveyReady(func() bool { readiness.Add(1); return false }))
	if err != nil {
		t.Fatal(err)
	}
	routes := router.New(running, stopped)

	if got := modelNames(t, routes, "kit-image"); !slices.Equal(got, []string{"first-checkpoint"}) {
		t.Fatalf("first read: %v", got)
	}
	before := lists.Load()
	mu.Lock()
	served = append(served, "second-checkpoint")
	mu.Unlock()
	provider.ModelsChanged()
	if n := lists.Load(); n != before {
		t.Fatalf("the provider was asked %d times with no read", n-before)
	}
	if got := modelNames(t, routes, "kit-image"); !slices.Equal(got, []string{"first-checkpoint", "second-checkpoint"}) {
		t.Fatalf("the next Models read: %v", got)
	}
	if got := modelNames(t, routes, "kit-stopped"); !slices.Equal(got, []string{"kept-checkpoint"}) {
		t.Fatalf("the stopped provider's kept reading: %v", got)
	}
	if n := stoppedLists.Load(); n != 0 {
		t.Fatalf("the stopped provider was asked %d times", n)
	}
	if readiness.Load() == 0 {
		t.Fatal("the stopped provider's readiness was never consulted")
	}
}
