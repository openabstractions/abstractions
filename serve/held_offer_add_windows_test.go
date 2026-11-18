//go:build windows

package main

import (
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// While no inventory source is read, a finished Download alone hosts its
// package's offer. When a source answers later, the full pass keeps that
// hosting as it is: no second recipe, no second held name, no record
// written. A pass with nothing held, as while every store is unread, leaves
// the hosting and its names in place.
func TestADownloadIsHostedBeforeAnySourceAnswers(t *testing.T) {
	h := newHeldPair(t)
	idle := func(string, string) bool { return false }
	before, _ := programRegistrationNow(h.k.run.d, h.key)
	if h.hosted(before.Spec.Providers[0]) {
		t.Fatal("the offer is hosted before any pass")
	}
	if _, err := h.p.addHeldOffers(t.Context(), h.bed.packing.packagesHeld(), idle); err != nil {
		t.Fatal(err)
	}
	added, _ := programRegistrationNow(h.k.run.d, h.key)
	if !h.hosted(added.Spec.Providers[0]) {
		t.Fatalf("no source read: the downloaded offer is not hosted: %+v", added.Spec.Providers[0].Recipes)
	}
	names := h.names(t)
	if len(names) != 2*len(h.digests) {
		t.Fatalf("names after the first pass: %v, want each file and its held name", names)
	}
	recipe := func(row registration.Registration) registration.ModelRecipe {
		at := slices.IndexFunc(row.Spec.Providers[0].Recipes, func(r registration.ModelRecipe) bool { return r.Model == h.model })
		return row.Spec.Providers[0].Recipes[at]
	}

	// The source answers: the full pass gives the same result.
	full := h.pass(t)
	after, _ := programRegistrationNow(h.k.run.d, h.key)
	if after.Revision != added.Revision || !sameObjects(recipe(after).Objects, recipe(added).Objects) {
		t.Fatalf("the full pass rewrote the hosting: %+v, was %+v", recipe(after), recipe(added))
	}
	if n := slices.IndexFunc(full.Recipes, func(r registration.ModelRecipe) bool { return r.Model == h.model }); n < 0 ||
		len(slices.DeleteFunc(slices.Clone(full.Recipes), func(r registration.ModelRecipe) bool { return r.Model != h.model })) != 1 {
		t.Fatalf("recipes after the full pass: %+v", full.Recipes)
	}
	if got := h.names(t); !slices.Equal(got, names) {
		t.Fatalf("names after the full pass: %v, want %v", got, names)
	}

	// Every store unread: the pass adds nothing and takes nothing away.
	if _, err := h.p.addHeldOffers(t.Context(), nil, idle); err != nil {
		t.Fatal(err)
	}
	still, _ := programRegistrationNow(h.k.run.d, h.key)
	if still.Revision != added.Revision || !slices.Equal(h.names(t), names) {
		t.Fatalf("a pass with nothing known changed the hosting: revision %s, names %v", still.Revision, h.names(t))
	}
}
