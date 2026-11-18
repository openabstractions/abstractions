package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The person's Remove of a hosted model takes its recipe from the
// registration and records the removal. The next held-offer pass leaves the
// model out and sweeps the held names no recipe keeps; the downloaded file
// stays. The Storage page lists it again once no recipe names it, and its
// removal there frees the bytes. A new Download of the offer, or hosting
// the model again, clears the removal.

// recipeDigests is every digest a recipe of any program registration
// names; false when the registrations could not be read.
func (p *runtimeProviders) recipeDigests(ctx context.Context) (map[string]bool, bool) {
	if p == nil || p.registrationDirectory == nil {
		return nil, false
	}
	d := p.registrationDirectory()
	if d == nil {
		return nil, false
	}
	records, _, _, _, _, err := d.programRegistrationsFor(ctx, true)
	if err != nil {
		return nil, false
	}
	out := map[string]bool{}
	for _, r := range records {
		for _, facet := range r.Spec.Providers {
			for _, recipe := range facet.Recipes {
				for _, o := range recipe.Objects {
					if o.Digest != "" {
						out[o.Digest] = true
					}
				}
			}
		}
	}
	return out, true
}

// clearModelHostRemoval drops the person's removal of model, as a new
// Download of its offer does.
func (p *runtimeProviders) clearModelHostRemoval(ctx context.Context, model string) error {
	removed, raw, err := p.modelHostRemovals()
	if err != nil || !slices.ContainsFunc(removed, func(r modelHostRemoval) bool { return r.Name == model }) {
		return err
	}
	next := slices.DeleteFunc(slices.Clone(removed), func(r modelHostRemoval) bool { return r.Name == model })
	var value any = next
	if len(next) == 0 {
		value = nil
	}
	return providerMutator(ctx, nil)(p.removedPath, raw, value)
}

// unnamed is models without those whose digest a recipe names; nil when the
// recipes could not be read, so no model is offered for cleanup.
func unnamed(models []storageservice.StoredModel, named map[string]bool, ok bool) []storageservice.StoredModel {
	if !ok {
		return nil
	}
	return slices.DeleteFunc(models, func(m storageservice.StoredModel) bool { return named[m.Digest] })
}

// recipeModels are the models the recipes of spec name.
func recipeModels(spec registration.RegistrationSpec) []string {
	var out []string
	for _, facet := range spec.Providers {
		for _, r := range facet.Recipes {
			if !slices.Contains(out, r.Model) {
				out = append(out, r.Model)
			}
		}
	}
	return out
}

// recordRecipeEdit records each model whose recipe the person's edit took
// away as removed, so the held-offer pass does not host it again, and
// clears the removal of each model the edit hosts again.
// recordHostingEdit records one edit of a package's hosted models, by
// store object and by recipe, and reports a record it could not write.
func (p *runtimeProviders) recordHostingEdit(ctx context.Context, hostedBefore, hostedAfter []hostedModel, recipesBefore, recipesAfter []string) {
	if err := p.recordModelHostEdit(ctx, hostedBefore, hostedAfter); err != nil {
		p.report(fmt.Errorf("model host removals: %w", err))
	}
	if err := p.recordRecipeEdit(ctx, recipesBefore, recipesAfter); err != nil {
		p.report(fmt.Errorf("model host removals: %w", err))
	}
}

// restoreModelHostRemovals writes prior back as the record of removals,
// after an edit whose record was written first was not applied.
func (p *runtimeProviders) restoreModelHostRemovals(ctx context.Context, prior []modelHostRemoval) {
	current, raw, err := p.modelHostRemovals()
	if err == nil && slices.Equal(current, prior) {
		return
	}
	var value any = prior
	if len(prior) == 0 {
		value = nil
	}
	if err := providerMutator(ctx, nil)(p.removedPath, raw, value); err != nil {
		p.report(fmt.Errorf("model host removals: %w", err))
	}
}

func (p *runtimeProviders) recordRecipeEdit(ctx context.Context, before, after []string) error {
	removed, raw, err := p.modelHostRemovals()
	if err != nil {
		return err
	}
	next := slices.Clone(removed)
	for _, model := range after {
		if !slices.Contains(before, model) {
			next = slices.DeleteFunc(next, func(r modelHostRemoval) bool { return r.Name == model })
		}
	}
	for _, model := range before {
		if slices.Contains(after, model) || slices.ContainsFunc(next, func(r modelHostRemoval) bool { return r.Name == model }) {
			continue
		}
		next = append(next, modelHostRemoval{Name: model})
	}
	if slices.Equal(next, removed) {
		return nil
	}
	slices.SortFunc(next, func(a, b modelHostRemoval) int {
		return strings.Compare(a.Name+"\x00"+a.Store, b.Name+"\x00"+b.Store)
	})
	var value any = next
	if len(next) == 0 {
		value = nil
	}
	return providerMutator(ctx, nil)(p.removedPath, raw, value)
}
