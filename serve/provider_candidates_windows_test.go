//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/resolverhost"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
)

func TestProviderCandidatesPublishWithoutReenteringWatchOnImageLoss(t *testing.T) {
	program := filepath.Join(t.TempDir(), "fixture-provider.exe")
	if err := os.WriteFile(program, []byte("inert fixture image"), 0600); err != nil {
		t.Fatal(err)
	}
	const name = "candidate-image-loss"
	f := providerFile{Version: providerFileVersion, Generation: "fixture-generation", Declaration: providerDeclaration{
		Name: name, Program: program, Endpoint: "fixture-native-provider", Transport: transportNative,
		Contracts: []string{inference.ImageContract}, Models: []string{"image:owner/fixture-model"},
		Resources:  []string{"profile:image"},
		Activation: wire.ActivationOnDemand.String(),
	}}
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[name] = s
	p.setMediated(map[string]mediatedProvider{f.bindingID(): {Endpoint: "fixture-mediated-provider", Ready: true}})
	p.followReturnedProviderImages(t.Context())
	t.Cleanup(func() { _ = p.Close() })

	if candidates := p.Candidates(); len(candidates) != 1 || !candidates[0].Ready || candidates[0].Reference.Provider != name {
		t.Fatal("fixture did not have a prepared mediated candidate", candidates)
	}
	var catalogue *resolverhost.Catalog
	var publications, reentries int
	publishing := false
	p.Watch(func() {
		// Match the Facade's single publication owner, with a sentinel
		// that records reentry instead of blocking on the same lock.
		if publishing {
			reentries++
			return
		}
		publishing = true
		defer func() { publishing = false }()
		var err error
		catalogue, err = resolverhost.New(p.Candidates())
		if err != nil {
			t.Fatal(err)
		}
		publications++
	})
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
	// An unrelated provider publication must consume the prepared state.
	p.notify("test event provider_candidates_windows_test 1")
	if reentries != 0 {
		t.Fatalf("Candidates reentered the synchronous Watch publication %d time(s)", reentries)
	}
	if publications != 1 || s.programUnavailable() {
		t.Fatal("catalogue publication changed the prepared image state", publications, s.state())
	}
	// The image observation owner records the loss and republishes once.
	p.recheckPrograms()
	if publications != 2 || reentries != 0 || s.imageBlockReason() != programMissingReason {
		t.Fatal("image observation did not publish exactly once", publications, reentries, s.state())
	}
	result, err := catalogue.ForCaller(func(wire.ServiceReference) bool { return true }).Resolve(wire.ResolveRequest{
		Capability: "abstraction.inference", Contracts: []string{inference.ImageContract}, Scope: wire.ScopeLocal,
	})
	if err != nil || result.Status == wire.ResolutionStatusResolved || result.Reference != nil {
		t.Fatal("the catalogue still offered the observed missing program", result, err)
	}
}
