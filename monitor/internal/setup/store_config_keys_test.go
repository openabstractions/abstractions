package setup

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

type fakeStoreRegistry struct {
	regs     []registration.Registration
	replaced []registration.RegistrationSpec
	expected []string
}

func (f *fakeStoreRegistry) Registrations(context.Context, string) (registration.Page, error) {
	return registration.Page{Outcome: registration.OutcomePage, Registrations: f.regs}, nil
}

func (f *fakeStoreRegistry) Replace(_ context.Context, expected string, spec registration.RegistrationSpec) (registration.Change, error) {
	f.expected = append(f.expected, expected)
	f.replaced = append(f.replaced, spec)
	for i := range f.regs {
		if f.regs[i].Spec.Program == spec.Program {
			f.regs[i].Spec, f.regs[i].Revision = spec, "rev-2"
		}
	}
	return registration.Change{Outcome: registration.OutcomeApplied, Revision: "rev-2"}, nil
}

// TestUpgradedPictureStoreKeepsItsListingAndGainsConfigKeys starts from the
// registration a registry@2 declaration leaves: the picture store facet
// with no configuration keys. Setup adds inventoryd's keys in place, keeps
// every other field and the store, and leaves a current registration alone.
func TestUpgradedPictureStoreKeepsItsListingAndGainsConfigKeys(t *testing.T) {
	program := `C:\Program Files\OpenAbstractions\inventoryd.exe`
	legacy := pictureStoreDeclaration(program, `C:\cfg\picture-store\inventoryd.json`).Declaration
	facet := registration.ProviderFacet{Name: legacy.Name, Arguments: legacy.Arguments, Endpoint: legacy.Endpoint,
		Services: legacy.Contracts, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
		Resources: legacy.Resources, Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{},
		Engines: []registration.EngineFact{}, Recipes: []registration.ModelRecipe{}, ConfigKeys: []string{}}
	before := registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	registry := &fakeStoreRegistry{regs: []registration.Registration{{Key: program, Spec: before, Revision: "rev-1"}}}

	if err := EnsureStoreConfigKeys(t.Context(), registry, program, pictureStoreProvider); err != nil {
		t.Fatal(err)
	}
	if len(registry.replaced) != 1 || registry.expected[0] != "rev-1" {
		t.Fatalf("replace calls %v at %v", registry.replaced, registry.expected)
	}
	after := *must(registration.DecodeRegistrationSpec(registration.EncodeRegistrationSpec(&registry.replaced[0])))
	if !slices.Equal(after.Providers[0].ConfigKeys, localsource.ConfigKeys()) {
		t.Fatalf("config keys %v", after.Providers[0].ConfigKeys)
	}
	after.Providers[0].ConfigKeys = []string{}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("registration changed beyond its keys:\n%+v\n%+v", after, before)
	}
	if !slices.Equal(registry.regs[0].Spec.Providers[0].Resources, []string{"store:" + localsource.SetupPictureStore}) {
		t.Fatalf("picture store not listed: %v", registry.regs[0].Spec.Providers[0].Resources)
	}
	if err := EnsureStoreConfigKeys(t.Context(), registry, program, pictureStoreProvider); err != nil || len(registry.replaced) != 1 {
		t.Fatalf("current registration edited again: %v %d", err, len(registry.replaced))
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
