//go:build windows

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/providerhost"
	router "github.com/openabstractions/abstraction-router/go"
)

// The supervisor of a running live-models provider holds one parked models@1
// Observe on it: a change the provider signals is read, kept as its reading
// and announced to the runtime's watchers, with no survey asking for it.
func TestSupervisorFollowsARunningProvidersModels(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("models-follow-%d", os.Getpid()))
	if err := listen.CanEver(endpoint, listen.Program); err != nil {
		t.Skipf("this platform's endpoint cannot carry Program proof: %v", err)
	}
	doneLeaf, err := listen.UseTestRuntimeLeaf(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(doneLeaf)
	var mu sync.Mutex
	served := []string{"first-checkpoint"}
	engineDown := false
	downSeen := make(chan struct{})
	var downOnce sync.Once
	inventory, err := router.NewImageEngine("kit-image", nil)
	if err != nil {
		t.Fatal(err)
	}
	inventory.ReportInventory(func(context.Context) ([]string, error) {
		mu.Lock()
		defer mu.Unlock()
		if engineDown {
			downOnce.Do(func() { close(downSeen) })
			return nil, errors.New("engine unreachable")
		}
		return slices.Clone(served), nil
	})
	store := t.TempDir()
	provider, err := providerhost.NewImage(providerhost.ImageConfig{Endpoint: endpoint, RuntimePrograms: []string{self}, Host: inventory,
		Engine: upstreamEngine{}, StoreRoot: store, RecordPath: filepath.Join(store, "uploads.json")})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	go func() {
		defer close(serving)
		if err := provider.Serve(ctx); err != nil {
			t.Log(err)
		}
	}()
	t.Cleanup(func() { cancel(); <-serving })

	readings := &liveReadings{path: filepath.Join(t.TempDir(), liveReadingsFile), report: func(err error) { t.Log(err) }}
	p := &runtimeProviders{principal: principal, liveReadings: readings, changes: make(chan struct{}), report: func(err error) { t.Log(err) }}
	s := &providerSupervisor{p: p, endpoint: endpoint, stop: make(chan struct{}), followWake: make(chan struct{}, 1)}
	s.file.Declaration.Name, s.file.Declaration.Program = "kit-image", self
	following, stopFollowing := context.WithCancel(t.Context())
	followed := make(chan struct{})
	go func() { defer close(followed); s.followModels(following) }()
	t.Cleanup(func() { stopFollowing(); <-followed })

	kept := func(want ...string) {
		t.Helper()
		for {
			p.mu.Lock()
			changed := p.changes
			p.mu.Unlock()
			reading, _ := readings.last(s.readingKey())
			var names []string
			for _, m := range reading {
				names = append(names, m.Model)
			}
			if slices.Equal(names, want) {
				return
			}
			select {
			case <-changed:
			case <-t.Context().Done():
				t.Fatalf("kept %v, want %v", names, want)
			}
		}
	}
	kept("first-checkpoint")
	mu.Lock()
	served = append(served, "second-checkpoint")
	mu.Unlock()
	provider.ModelsChanged()
	kept("first-checkpoint", "second-checkpoint")
	// A short engine outage pauses the follow; the next request handed to
	// the provider takes it up again and a model added meanwhile shows.
	mu.Lock()
	engineDown = true
	mu.Unlock()
	provider.ModelsChanged()
	select {
	case <-downSeen:
	case <-t.Context().Done():
		t.Fatal("the provider never read its engine down")
	}
	mu.Lock()
	engineDown = false
	served = append(served, "third-checkpoint")
	mu.Unlock()
	s.wakeFollow()
	kept("first-checkpoint", "second-checkpoint", "third-checkpoint")
	// The follow ends with the provider, before its own context does.
	cancel()
	<-serving
	select {
	case <-followed:
	case <-t.Context().Done():
		t.Fatal("the follow outlived the provider")
	}
}
