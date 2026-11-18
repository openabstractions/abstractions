package setup

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-identity/fileid"
	localsource "github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// StoreRegistry is the registry@3 reading and editing Setup uses to keep an
// inventoryd store provider's configuration keys.
type StoreRegistry interface {
	Registrations(ctx context.Context, cursor string) (registration.Page, error)
	Replace(ctx context.Context, expected string, spec registration.RegistrationSpec) (registration.Change, error)
}

// SetupStoreRegistry binds the runtime's registry@3. Tests replace it.
var SetupStoreRegistry = func(ctx context.Context) (StoreRegistry, error) {
	c, err := discoverRuntime().ResolveRegistryV3(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return storeRegistryV3{c}, nil
}

type storeRegistryV3 struct{ c *registration.RegistryV3Client }

func (r storeRegistryV3) Registrations(ctx context.Context, cursor string) (registration.Page, error) {
	return r.c.WithContext(ctx).Registrations(cursor, 64)
}

func (r storeRegistryV3) Replace(ctx context.Context, expected string, spec registration.RegistrationSpec) (registration.Change, error) {
	return r.c.WithContext(ctx).Replace(expected, spec)
}

// errStoreRegistrationMissing is a store provider with no registry@3
// registration under its program.
var errStoreRegistrationMissing = errors.New("the store provider has no registration")

// EnsureStoreConfigKeys makes the registry@3 registration of the inventoryd
// store provider named facet list exactly inventoryd's configuration keys.
// registry@3 and registry@2 share one record per program: a provider that
// Setup declared through registry@2 is the same registration, and Replace
// adds the keys to it in place, keeping every other field. A registration
// that already lists the keys is left unchanged.
func EnsureStoreConfigKeys(ctx context.Context, registry StoreRegistry, program, facet string) error {
	want := localsource.ConfigKeys()
	cursor := ""
	for {
		page, err := registry.Registrations(ctx, cursor)
		if err != nil {
			return err
		}
		if page.Outcome != registration.OutcomePage {
			return fmt.Errorf("registrations: %s %s", page.Outcome.String(), page.Reason)
		}
		for _, reg := range page.Registrations {
			if !fileid.SamePathName(reg.Spec.Program, program) {
				continue
			}
			index := slices.IndexFunc(reg.Spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == facet })
			if index < 0 {
				continue
			}
			if slices.Equal(reg.Spec.Providers[index].ConfigKeys, want) {
				return nil
			}
			spec, err := registration.DecodeRegistrationSpec(registration.EncodeRegistrationSpec(&reg.Spec))
			if err != nil {
				return err
			}
			spec.Providers[index].ConfigKeys = want
			change, err := registry.Replace(ctx, reg.Revision, *spec)
			if err != nil {
				return err
			}
			if change.Outcome != registration.OutcomeApplied {
				return fmt.Errorf("the store provider's configuration keys were not written: %s %s", change.Outcome.String(), change.Reason)
			}
			return nil
		}
		if page.Cursor == "" {
			return errStoreRegistrationMissing
		}
		cursor = page.Cursor
	}
}
