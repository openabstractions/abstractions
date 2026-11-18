package main

import (
	"context"
	"maps"
	"slices"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
)

// heldOfferPlacer gives a file of the runtime's model store a name the
// provider reads (heldPlaces) and removes the names no recipe keeps.
type heldOfferPlacer interface {
	place(digest, plain, name string) (store, object string, ok bool)
	sweep(keep map[string]bool)
}

// heldOfferPlacing is the placer for the held folder root and the plain
// file of a digest the model catalogue records; ok is false while the model
// store is closed or root is not known.
type heldOfferPlacing func(root string) (placer heldOfferPlacer, plain func(digest string) (string, bool), ok bool)

// heldPlacing is the runtime's held folder at root, with the catalogue's
// plain file of each digest. A plain file inside the held folder is never
// its own source.
func (p *runtimePacking) heldPlacing(root string) (heldOfferPlacer, func(string) (string, bool), bool) {
	if p == nil || root == "" {
		return nil, nil, false
	}
	s := p.store.Load()
	if s == nil {
		return nil, nil, false
	}
	places := heldPlaces{root: root, names: s.catalogue, logf: p.logf}
	plain := func(digest string) (string, bool) {
		entry, ok := s.catalogue.Lookup(digest)
		if !ok {
			return "", false
		}
		for _, r := range entry.Representations {
			if r.Kind != modelpack.KindPlain || r.Damaged || r.Path == "" {
				continue
			}
			if fileid.Inside(r.Path, places.root) {
				continue
			}
			return r.Path, true
		}
		return "", false
	}
	return places, plain, true
}

// placedHeld is held with each file of offer that the runtime's model store
// holds only by its digest named by its place in the held folder; a file the
// held folder already lists keeps its name there. A file of the model store
// with no place is left out, so its offer keeps its Download row. The plain
// file comes from the model catalogue's record of the digest.
func placedHeld(held map[string]heldFile, offer registration.ModelOffer, placer heldOfferPlacer, plain func(string) (string, bool)) map[string]heldFile {
	out := held
	cloned := false
	for _, file := range offer.Files {
		h, ok := held[file.Artifact.Digest]
		if !ok || h.store != packageStoreName || h.object != file.Artifact.Digest {
			continue
		}
		if !cloned {
			out, cloned = cloneHeld(held), true
		}
		delete(out, file.Artifact.Digest)
		if placer == nil || plain == nil {
			continue
		}
		path, ok := plain(file.Artifact.Digest)
		if !ok {
			continue
		}
		if store, object, ok := placer.place(file.Artifact.Digest, path, file.Name); ok {
			out[file.Artifact.Digest] = heldFile{store, object}
		}
	}
	return out
}

func cloneHeld(held map[string]heldFile) map[string]heldFile {
	out := make(map[string]heldFile, len(held))
	for k, v := range held {
		out[k] = v
	}
	return out
}

// recipeKeep adds the held-folder key of every digest the recipes of spec
// name to keep.
func recipeKeep(keep map[string]bool, spec registration.RegistrationSpec) {
	for _, facet := range spec.Providers {
		for _, r := range facet.Recipes {
			for _, o := range r.Objects {
				if key := heldPlaceKey(o.Digest); key != "" {
					keep[key] = true
				}
			}
		}
	}
}

// recipeKeepAll is the held-folder key of every digest a recipe of any
// program registration names, or nil when one registration could not be
// read: a registration that cannot be read may still name a recipe.
func recipeKeepAll(ctx context.Context, s *applicationV3Registrations, entries map[string]applicationV3Registration) map[string]bool {
	keep := map[string]bool{}
	every := slices.Sorted(maps.Keys(s.programs))
	every = append(every, slices.Sorted(maps.Keys(s.legacyPrograms))...)
	for _, key := range every {
		spec, err := s.programSpec(ctx, key, entries)
		if err != nil {
			return nil
		}
		recipeKeep(keep, spec)
	}
	return keep
}
