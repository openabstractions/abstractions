package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"slices"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	lend "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// errNotOwnRecipe refuses a damage report whose digest and target no recipe
// of the caller's own provider facets names.
var errNotOwnRecipe = errors.New("damage report: no recipe of the caller's own provider names the digest or target")

// ownRecipeDamageReports admits a damage report from a provider program on a
// digest or target that a recipe object of its own provider facets names,
// as ObserveOwn returns them to it. The supervised residency is admitted for
// the recipe objects of its borrowers, and the declared lending provider for
// a target its ledger holds a lend of.
func ownRecipeDamageReports(d *applicationDirectory, providers *runtimeProviders) storageservice.ReportPolicy {
	return func(ctx context.Context, peer *identity.Peer, digest, target string) error {
		if peer == nil {
			return errNotOwnRecipe
		}
		path, err := peer.Path.AtLeast(identity.ProofBound)
		if err != nil {
			return errNotOwnRecipe
		}
		if s := providers.residencySupervisorOf(path); s != nil {
			named, err := d.programRecipesName(ctx, providers.residencyBorrowersNow(s.file.Declaration.Arguments), digest, target)
			if err != nil {
				return fmt.Errorf("%w: %w", storageservice.ErrPolicyUnavailable, err)
			}
			if named {
				return nil
			}
		}
		if providers.lendingSupervisorOf(path) != nil && target != "" {
			lent, err := providers.lentTarget(ctx, target)
			if err != nil {
				return fmt.Errorf("%w: %w", storageservice.ErrPolicyUnavailable, err)
			}
			if lent {
				return nil
			}
		}
		held, err := openOwnRegistrationImage(ctx, peer, path)
		if err != nil {
			return errNotOwnRecipe
		}
		defer held.Close()
		rows, err := d.ownRegistrationRows(ctx, held)
		if err != nil {
			return fmt.Errorf("%w: %w", storageservice.ErrPolicyUnavailable, err)
		}
		if recipesName(rows, digest, target) {
			return nil
		}
		return errNotOwnRecipe
	}
}

// recipesName reports whether a recipe object of rows' provider facets
// carries digest, or is the store/object target names.
func recipesName(rows []applications.OwnRegistration, digest, target string) bool {
	for _, row := range rows {
		if providerRecipesName(row.Providers, digest, target) {
			return true
		}
	}
	return false
}

// providerRecipesName reports whether a recipe object of providers carries
// digest, or is the store/object target names.
func providerRecipesName(providers []registration.ProviderFacet, digest, target string) bool {
	for _, provider := range providers {
		for _, recipe := range provider.Recipes {
			for _, o := range recipe.Objects {
				if o.Digest == digest || target != "" && o.Store+"/"+o.Object == target {
					return true
				}
			}
		}
	}
	return false
}

// programRecipesName reports whether a recipe object of a provider record of
// one of programs carries digest, or is the target: the recipes each of
// those programs reads as its own.
func (d *applicationDirectory) programRecipesName(ctx context.Context, programs []string, digest, target string) (bool, error) {
	if len(programs) == 0 {
		return false, nil
	}
	if !d.lock(ctx) {
		return false, ctx.Err()
	}
	defer d.unlock()
	if d.v3 == nil {
		return false, nil
	}
	named := false
	err := d.withRegistrationReadLocked(ctx, func(map[string]legacy.ApplicationDescriptor) error {
		s := d.v3
		for _, programKey := range s.programKeys() {
			record, ok := s.programRecord(programKey)
			if !ok {
				continue
			}
			program := s.programSources[programKey].Program
			if !slices.ContainsFunc(programs, func(p string) bool { return oasetup.SamePrograms(p, program) }) {
				continue
			}
			if providerRecipesName(record.Spec.Providers, digest, target) {
				named = true
				return nil
			}
		}
		return nil
	})
	return named, err
}

// residencySupervisorOf is the supervised residency when program is its
// declared program, nil otherwise.
func (p *runtimeProviders) residencySupervisorOf(program string) *providerSupervisor {
	if p == nil {
		return nil
	}
	if s := p.residencySupervisor(); s != nil && oasetup.SamePrograms(s.file.Declaration.Program, program) {
		return s
	}
	return nil
}

// lendingSupervisorOf is the declared lending provider when program is its
// declared program, nil otherwise.
func (p *runtimeProviders) lendingSupervisorOf(program string) *providerSupervisor {
	if p == nil {
		return nil
	}
	if s := p.lendingSupervisor(); s != nil && oasetup.SamePrograms(s.file.Declaration.Program, program) {
		return s
	}
	return nil
}

// lentTarget reports whether the lending provider's ledger holds a lend of
// the store/object target.
func (p *runtimeProviders) lentTarget(ctx context.Context, target string) (bool, error) {
	client, reason := p.lendingProvider(ctx)
	if client == nil {
		return false, errors.New(reason)
	}
	continuation := ""
	for pages := 0; pages < 64; pages++ {
		page, err := client.Lends(continuation, lendingPageLimit)
		if err != nil {
			return false, err
		}
		if page.Outcome != lend.LendsOutcomePage {
			return false, errors.New("the ledger reads " + page.Outcome.String())
		}
		for _, e := range page.Lends {
			if e.Store+"/"+e.Object == target {
				return true, nil
			}
		}
		if page.Complete {
			return false, nil
		}
		continuation = page.Continuation
	}
	return false, errors.New("the ledger did not end")
}
