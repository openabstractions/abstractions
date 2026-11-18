package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// TestRegistryRefusesARuntimeServiceEndpoint declares a provider whose
// endpoint is a service the runtime serves itself. Registration refuses it
// and logs one line: a provider that answers on its runtime leaf receives the
// runtime's calls to its declared endpoint (listen.Route).
func TestRegistryRefusesARuntimeServiceEndpoint(t *testing.T) {
	state := testRights(t, t.TempDir())
	if err := state.install([]string{ActionProviderManage}, nil); err != nil {
		t.Fatal(err)
	}
	caller := rwire.Subject{Account: state.owner, Program: filepath.Join(t.TempDir(), "declarer.exe")}
	if err := state.policy.Set(caller, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	var logged []string
	registry := &runtimeRegistry{operator: &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: state}},
		providers: &runtimeProviders{report: func(err error) { logged = append(logged, err.Error()) }}}
	program := filepath.Join(t.TempDir(), "provider.exe")
	for _, endpoint := range []string{"config-v1", "rights-authorization-v1"} {
		logged = nil
		declaration := wire.Declaration{Name: "collides", Program: program, Arguments: []string{}, Endpoint: endpoint,
			Transport: wire.DeclarationTransportNative, Contracts: []string{inference.Contract}, Activation: wire.ActivationAttach}
		result := registry.Declare(context.Background(), inference.Subject{Account: caller.Account, Program: caller.Program}, "", declaration)
		if result.Outcome != wire.DeclarationEditOutcomeInvalid || result.Reason != "endpoint" {
			t.Fatalf("a provider declaring %s: %+v", endpoint, result)
		}
		if len(logged) != 1 || !strings.Contains(logged[0], endpoint) {
			t.Fatalf("a provider declaring %s logged %q, want one line naming it", endpoint, logged)
		}
	}
}
