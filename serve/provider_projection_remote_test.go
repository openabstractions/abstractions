package main

import (
	"os"
	"path/filepath"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// A remote's router host admits only its supervisor's current binding. The
// registry projection that replaces, adds or retires a remote binding renews
// the router hosts; one that keeps every remote binding leaves them alone.
func TestProviderProjectionRenewsRouterHostsForRemoteBindings(t *testing.T) {
	p, err := openFixtureProviders(t, t.TempDir(), false, func(error) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	renewals := 0
	p.mu.Lock()
	p.remotesChanged = func() error { renewals++; return nil }
	p.mu.Unlock()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trust := t.TempDir()
	remote := providerFile{Version: providerFileVersion, Generation: "before", Source: declarationSourceProduct,
		Declaration: providerDeclaration{Name: "projection-remote", Endpoint: "tls://127.0.0.1:1", Transport: transportRemote,
			Contracts: []string{inference.Contract}, Activation: wire.ActivationRemote.String(),
			Remote: &inferenceRemoteTrust{ServerName: "fixture", Roots: filepath.Join(trust, "roots.pem"),
				Certificate: filepath.Join(trust, "client.pem"), Key: filepath.Join(trust, "client.key")}}}
	local := providerFile{Version: providerFileVersion, Generation: "before", Source: declarationSourceProduct,
		Declaration: providerDeclaration{Name: "projection-local", Program: program, Endpoint: "projection-local",
			Transport: transportNative, Contracts: []string{inference.Contract}, Activation: wire.ActivationOnDemand.String(),
			Arguments: []string{providerEndpointToken}}}
	replaced := remote
	replaced.Generation = "after"
	localReplaced := local
	localReplaced.Generation = "after"
	for _, step := range []struct {
		name  string
		files []providerFile
		renew bool
	}{
		{"the remote is added", []providerFile{remote, local}, true},
		{"every binding is kept", []providerFile{remote, local}, false},
		{"only a local binding is replaced", []providerFile{remote, localReplaced}, false},
		{"the remote binding is replaced", []providerFile{replaced, localReplaced}, true},
		{"the remote is retired", []providerFile{localReplaced}, true},
	} {
		before := renewals
		projectProviderFiles(t, p, step.files)
		if renewed := renewals != before; renewed != step.renew {
			t.Fatalf("%s: router hosts renewed %v, want %v", step.name, renewed, step.renew)
		}
	}
}
