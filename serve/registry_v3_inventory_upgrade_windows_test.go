//go:build windows

package main

import (
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"

	cwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
)

// TestLegacyPictureStoreTakesConfigKeysByReplace declares the picture store
// through registry@2 as an upgraded machine has it, adds inventoryd's
// configuration keys through registry@3 Replace of the same record, and
// checks that the registry@2 view still lists the store unchanged.
func TestLegacyPictureStoreTakesConfigKeysByReplace(t *testing.T) {
	r, run, caller, program := registry3UnsignedPersonFixture(t)
	run.d.programConfigKeyKnown = func(key string) bool {
		return slices.ContainsFunc(cwire.ConfigKeyDescriptors(), func(c cwire.KeyDescriptor) bool { return c.Key == key })
	}
	const name = "oa-setup-picture"
	store := "store:" + localsource.SetupPictureStore
	declaration := wire.Declaration{Name: name, Program: program,
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--config", `C:\cfg\inventoryd.json`, "--config-roots-only"},
		Endpoint:  name, Transport: wire.DeclarationTransportNative, Contracts: []string{inventorySourceContract},
		Guarantees: []string{}, Resources: []string{store}, Models: []string{},
		Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider}
	listed := func() wire.Declaration {
		t.Helper()
		list := r.Declarations(run.ctx, caller)
		i := slices.IndexFunc(list.Declarations, func(s wire.DeclarationState) bool { return s.Declaration.Name == name })
		if list.Outcome != wire.DeclarationListOutcomePage || i < 0 {
			t.Fatalf("picture store not listed: %+v", list)
		}
		return list.Declarations[i].Declaration
	}
	if out := r.Declare(run.ctx, caller, r.Declarations(run.ctx, caller).Revision, declaration); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("legacy Declare: %+v", out)
	}
	before := listed()

	rows, _, _, _, _, err := run.d.programRegistrations(run.ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(row registration.Registration) bool {
		return slices.ContainsFunc(row.Spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == name })
	})
	if i < 0 {
		t.Fatalf("legacy declaration has no registry@3 record: %+v", rows)
	}
	record := rows[i]
	spec := record.Spec
	f := slices.IndexFunc(spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == name })
	if len(spec.Providers[f].ConfigKeys) != 0 {
		t.Fatalf("legacy facet already lists keys: %v", spec.Providers[f].ConfigKeys)
	}
	spec.Providers[f].ConfigKeys = localsource.ConfigKeys()
	if out := r.registerProgram(run.ctx, caller, record.Revision, false, spec, fileid.Self); out.Outcome != registration.OutcomeApplied {
		t.Fatalf("registry@3 Replace: %+v", out)
	}
	after, found := programRegistrationNow(run.d, record.Key)
	if !found || len(after.Spec.Providers) != len(record.Spec.Providers) ||
		!slices.Equal(after.Spec.Providers[f].ConfigKeys, localsource.ConfigKeys()) {
		t.Fatalf("replace did not keep one record with the keys: %+v", after)
	}
	now := listed()
	if string(wire.EncodeDeclaration(&now)) != string(wire.EncodeDeclaration(&before)) || !slices.Equal(now.Resources, []string{store}) {
		t.Fatalf("registry@2 view changed:\n%+v\n%+v", now, before)
	}
}
