//go:build windows

package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// upgradedModelHost is a model host the person kept, with modelhostd in the
// per-machine installation's folder and the installed Presenter the runtime
// admits beside it.
func upgradedModelHost(t *testing.T) (*keptModelHost, string) {
	t.Helper()
	tools := installedPerMachine(t)
	saved := standingOriginalName
	t.Cleanup(func() { standingOriginalName = saved })
	standingOriginalName = func(string) string { return "" }
	k := newKeptModelHostIn(t, tools)
	presenter := filepath.Join(tools, "OpenAbstractions Presenter.exe")
	if err := os.WriteFile(presenter, []byte("MZ"), 0o755); err != nil {
		t.Fatal(err)
	}
	k.registry.providers.admittedOperator = func(component, program string) bool {
		return component == "oa:presenter" && oasetup.SamePrograms(program, presenter)
	}
	rights := k.registry.operator.credentials.runtimeRights
	if err := rights.policy.Set(rwire.Subject{Account: rights.owner, Program: presenter}, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	return k, presenter
}

// reregister registers facet again as caller, through the typed registry
// the Presenter's plan writes to.
func (k *keptModelHost) reregister(t *testing.T, caller string, facet registration.ProviderFacet) registration.Change {
	t.Helper()
	row, _ := k.facet(t)
	spec := row.Spec
	spec.Providers = []registration.ProviderFacet{facet}
	return k.registry.registerProgram(t.Context(), inference.Subject{Account: k.caller.Account, Program: caller}, row.Revision, false, spec, fileid.Self)
}

// The chat config key exemption is machineCoreModelContext's: a residency
// facet on a per-machine core record that adds a chat config key widens.
func TestStandingCarryExemptsChatKeysOnlyForTheCoreChatFacet(t *testing.T) {
	residency := registration.ProviderFacet{Name: "residency", Arguments: []string{"serve", argEndpoint, providerEndpointToken},
		Activation: registration.ActivationOnDemand}
	added := cloneProviderFacet(residency)
	added.ConfigKeys = []string{hostdeclaration.PromptCachePersistKey}
	source := applicationV3Source{Program: filepath.Join(t.TempDir(), "residencyd.exe"), MachineCore: true}
	if why := standingWidensNothing(residency, added, source); why != "config key "+hostdeclaration.PromptCachePersistKey {
		t.Fatalf("a residency facet's added chat config key: %q", why)
	}
}
