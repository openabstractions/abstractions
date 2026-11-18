package main

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/openabstractions/abstractions/mcp-gateway/product"

	facade "github.com/openabstractions/abstraction-facade/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
)

// accountDefaultStore is the part of selection-operator@2 that Remove
// changes. Tests replace it.
type accountDefaultStore interface {
	ReadAccountDefault(name string) (iwire.SelectionReadV2, error)
	PutAccountDefault(revision string, policy iwire.SelectionPolicyV2) (iwire.SelectionChange, error)
	DeleteAccountDefault(revision, name string) (iwire.SelectionChange, error)
}

var removeSelectionStore = func(ctx context.Context) (accountDefaultStore, error) {
	c, err := panelMachine().ResolveInferenceSelectionOperatorV2(ctx, facade.Requirements{Scope: facade.ScopeLocal})
	if err != nil {
		return nil, err
	}
	return c.WithContext(ctx), nil
}

// accountDefaultNames are the account defaults a person saves: each
// profile's own name and its generic oa-<profile>-default.
var accountDefaultNames = func() []string {
	var names []string
	for _, profile := range []string{"chat", "image", "embed", "transcription", "speech", "live", "video"} {
		names = append(names, profile, "oa-"+profile+"-default")
	}
	return names
}()

// forgetRemovedModel drops every local candidate naming one of models from
// the account defaults. A default left with no candidate is deleted, and the
// runtime then picks a model here for it.
func forgetRemovedModel(ctx context.Context, models []string) error {
	if len(models) == 0 {
		return nil
	}
	store, err := removeSelectionStore(ctx)
	if err != nil {
		return err
	}
	for _, name := range accountDefaultNames {
		read, err := store.ReadAccountDefault(name)
		if err != nil {
			return err
		}
		if read.Outcome == iwire.SelectionReadOutcomeUnknown || read.Policy == nil {
			continue
		}
		if read.Outcome != iwire.SelectionReadOutcomeFound {
			return fmt.Errorf("the %s default cannot be read: %s", name, read.Outcome)
		}
		kept := slices.DeleteFunc(slices.Clone(read.Policy.Candidates), func(c iwire.SelectionCandidateV2) bool {
			return c.Placement == iwire.CandidatePlacementLocal && slices.Contains(models, c.Model)
		})
		if len(kept) == len(read.Policy.Candidates) {
			continue
		}
		var change iwire.SelectionChange
		if len(kept) == 0 {
			change, err = store.DeleteAccountDefault(read.Revision, name)
		} else {
			change, err = store.PutAccountDefault(read.Revision, iwire.SelectionPolicyV2{Name: name, Candidates: kept})
		}
		if err != nil {
			return err
		}
		if change.Outcome != iwire.EditOutcomeApplied {
			return fmt.Errorf("the %s default was not changed: %s %s", name, change.Outcome, change.Reason)
		}
	}
	return nil
}

// modelsNoLongerListed returns the names among models that the runtime no
// longer lists after one copy left the model host: a name another hosted
// copy keeps, or that another host or a paired PC serves, stays in
// the saved defaults. An unreadable model list keeps every name.
func (p *servicePanel) modelsNoLongerListed(ctx context.Context, models []string, hosted []modelHostHostedEntry) []string {
	if len(models) == 0 {
		return nil
	}
	catalog, err := libraryReadCatalog(ctx)
	if err != nil {
		slog.Warn("removed model stays in saved defaults: the model list cannot be read: {cause}", "component", "models", "models", models, "cause", err)
		return nil
	}
	listed := map[string]bool{}
	for _, item := range hosted {
		listed[item.Name] = true
	}
	for _, family := range catalog.Models {
		for _, alias := range family.Names {
			if alias.Host != "" && alias.Host != product.ModelHost {
				listed[alias.Name] = true
			}
		}
	}
	return slices.DeleteFunc(slices.Clone(models), func(name string) bool { return listed[name] })
}
