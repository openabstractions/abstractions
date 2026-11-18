package main

import (
	"slices"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
)

// TestManagedBindingsDropRemovedDeclaration checks that a binding the last
// host pass no longer builds stops answering as managed.
func TestManagedBindingsDropRemovedDeclaration(t *testing.T) {
	f := newDeclarerFixture(t)
	stale := &router.Host{BindingID: "binding-removed"}
	f.p.publishManagedBindings(map[string]bool{stale.BindingID: true}, true)
	if !f.p.managedHost(stale) {
		t.Fatal("the published binding does not answer")
	}
	f.p.nativeInferenceHosts()
	if f.p.managedHost(stale) {
		t.Fatal("a binding with no declaration still answers as managed after a complete pass")
	}
}

// TestManagedBindingsKeepADeclarationThePassSkips checks that a router host
// an earlier pass built still answers without the providers lock after a
// later pass builds no servable host for its declaration, as while its
// program is missing.
func TestManagedBindingsKeepADeclarationThePassSkips(t *testing.T) {
	f := newDeclarerFixture(t)
	d := setupDeclaration("example-image", f.program("example-provider.exe"), t.TempDir())
	d.Contracts = []string{inference.Contract}
	d.Models = []string{"model"}
	d.Resources = []string{"card:0", "profile:chat"}
	f.declare(t, f.program("Abstraction Panel.exe"), d)
	f.p.mu.Lock()
	supervisor := f.p.supervisors["example-image"]
	if supervisor != nil {
		supervisor.endpoint = `\\.\pipe\modelhost-managed-skip`
	}
	f.p.mu.Unlock()
	if supervisor == nil {
		t.Fatal("the declared model host has no supervisor")
	}
	hosts := f.p.nativeInferenceHosts()
	i := slices.IndexFunc(hosts, func(h *router.Host) bool { return h.Name == "example-image" })
	if i < 0 {
		t.Fatalf("the declared model host built no native router host: %v", hosts)
	}
	built := hosts[i]
	supervisor.mu.Lock()
	supervisor.missing = true
	supervisor.mu.Unlock()
	// While the program is missing, the pass lists the models on a host that
	// names the missing program and serves nothing.
	if slices.ContainsFunc(f.p.nativeInferenceHosts(), func(h *router.Host) bool {
		return h.Name == "example-image" && (h == built || h.Unavailable == nil || h.Unavailable() == "")
	}) {
		t.Fatal("the pass still built a servable model host while its program is missing")
	}

	f.p.mu.Lock()
	answered := make(chan bool, 1)
	go func() { answered <- f.p.managedHost(built) }()
	select {
	case managed := <-answered:
		f.p.mu.Unlock()
		if !managed {
			t.Fatal("the model host no longer answers as managed")
		}
	case <-testWait(t):
		f.p.mu.Unlock()
		t.Fatal("managedHost waited for the providers lock")
	}
}

// A native host the published bindings do not name answers without the
// providers lock: a manifest check reads it while the providers, reading
// registrations at start, hold that lock.
func TestManagedNativeHostTakesNoLock(t *testing.T) {
	f := newDeclarerFixture(t)
	f.p.mu.Lock()
	defer f.p.mu.Unlock()
	if f.p.managedHost(&router.Host{BindingID: "binding-unpublished", Wire: router.WireNative}) {
		t.Fatal("an unpublished native binding answered as managed")
	}
}
