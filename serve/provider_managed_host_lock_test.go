package main

import (
	"slices"
	"testing"

	inference "github.com/openabstractions/abstraction-inference/go"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// An app manifest that requests a chat on the model host is validated while
// the applications directory is held, and validation reads the first-use tier
// of complete on host:modelhost. A router survey's image check holds the
// providers lock while it waits for that directory. The tier read for the
// model host's native router host must answer while the providers lock is
// held, or the runtime's app list stops answering.
func TestModelHostTierAnswersWhileProvidersAreLocked(t *testing.T) {
	f := newDeclarerFixture(t)
	d := setupDeclaration(product.ModelHost, f.program("modelhostd.exe"), t.TempDir())
	d.Contracts = []string{inference.Contract}
	d.Models = []string{"model"}
	d.Resources = []string{"card:0", "profile:chat"}
	f.declare(t, f.program("Abstraction Panel.exe"), d)
	f.p.mu.Lock()
	supervisor := f.p.supervisors[product.ModelHost]
	if supervisor != nil && supervisor.endpoint == "" {
		// The fixture launches nothing; the host needs the address a launch names.
		supervisor.endpoint = `\\.\pipe\modelhost-tier-lock`
	}
	f.p.mu.Unlock()
	if supervisor == nil {
		t.Fatal("the declared model host has no supervisor")
	}
	hosts := f.p.nativeInferenceHosts()
	if !slices.ContainsFunc(hosts, func(h *router.Host) bool { return h.Name == product.ModelHost }) {
		t.Fatalf("the declared model host built no native router host: %v", hosts)
	}
	var a runtimeAsks
	a.useTierFacts(func() []*router.Host { return hosts }, f.p.managedHost, nil)

	f.p.mu.Lock()
	answered := make(chan bool, 1)
	go func() { answered <- a.tierFacts.LocalServer(product.ModelHost) }()
	select {
	case routine := <-answered:
		f.p.mu.Unlock()
		if !routine {
			t.Fatal("local chat through the model host is not routine for complete")
		}
	case <-testWait(t):
		f.p.mu.Unlock()
		t.Fatal("the first-use tier waited for the providers lock")
	}
}
