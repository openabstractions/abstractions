package main

import (
	"context"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// The runtime keeps the hosted models of the installed engine package that
// takes models a person adds in step with the stores, as it did for 0.9.0's
// model host: a chat GGUF that appears is hosted, one whose file left a
// store read completely is dropped, and a model the person removed stays out
// (modelHostRemovals). The package is the one enabled facet that lists an
// engine and serves chat (packageFacets), or among several the one that
// already hosts models (packageReconcileTarget). Each change is the same facet edit the command makes
// (hostModelInFacet, unhostObjectFromFacet).

// packageUnchanged ends a registry edit that has nothing to write.
var packageUnchanged = registration.Change{Outcome: registration.OutcomeConflict, Reason: "unchanged"}

// programRegistrationEditWrites runs edit on a private copy of the
// registrations read from their files and reports whether it would write.
// A pass whose edit writes nothing then opens no registration edit, which
// withdraws the host binding view and surveys the hosts again: an inventory
// read that changes nothing starts no further read. A copy that cannot be
// read answers true, and the caller makes the edit.
func (d *applicationDirectory) programRegistrationEditWrites(ctx context.Context, edit func(*applicationV3Registrations, map[string]applicationV3Registration) (registration.Change, error)) bool {
	writes := true
	err := d.readOfferRegistration(ctx, func(s *applicationV3Registrations) error {
		out, err := edit(s, maps.Clone(s.entries))
		writes = err != nil || out != packageUnchanged
		return nil
	})
	return err != nil || writes
}

// awaitHostWritesPublished waits, within ctx, until the host view of the
// registry writes already made is published, so a pass's own write is the
// next one after a published view and its host carry can be proved. A view
// that is not published in time leaves the pass to write without a proved
// carry: the person is asked.
func (p *runtimeProviders) awaitHostWritesPublished(ctx context.Context) {
	if p == nil || p.hostBindings == nil {
		return
	}
	if err := p.hostBindings.awaitSettled(ctx); err != nil && ctx.Err() == nil {
		log.Printf("engine packages: the host view was not published before a pass's edit; a host permit may be asked again: %v", err)
	}
}

// packageFacetHosted is the models one facet hosts by a store object: its
// recipes' model objects, then the --model words its line carries, as a
// takeover keeps 0.9.0's line.
func packageFacetHosted(f registration.ProviderFacet) []hostedModel {
	var out []hostedModel
	for _, recipe := range f.Recipes {
		m := hostedModel{Name: recipe.Model}
		if _, ok := singlePartRole(recipe); !ok {
			continue
		}
		for _, o := range recipe.Objects {
			switch {
			case o.Store != "" && m.Store == "":
				m.Store, m.Object = o.Store, o.Object
			case o.Digest != "" && m.Content == "":
				m.Content = o.Digest
			}
		}
		if m.Store != "" {
			out = append(out, m)
		}
	}
	_, words := readServeArguments(f.Arguments)
	for _, m := range words {
		if !slices.ContainsFunc(out, func(o hostedModel) bool { return o.Store == m.Store && o.Object == m.Object }) {
			out = append(out, m)
		}
	}
	return out
}

// hostModelInFacet makes facet host name from objects through engine: one
// recipe for the name, replacing an earlier one, and the scoped chat model.
func hostModelInFacet(facet *registration.ProviderFacet, engine, name string, objects ...registration.RecipeObject) {
	facet.Recipes = slices.DeleteFunc(slices.Clone(facet.Recipes), func(r registration.ModelRecipe) bool { return r.Model == name })
	facet.Recipes = append(facet.Recipes, registration.ModelRecipe{Model: name, Engine: engine, Modalities: []string{packageHostModality},
		Objects: objects})
	scoped := registration.ScopedModel{Modality: packageHostModality, Model: name}
	if !slices.Contains(facet.Models, scoped) {
		facet.Models = append(slices.Clone(facet.Models), scoped)
	}
}

// recipeObjects are the recipe objects of m under role: its store object,
// and its content digest beside it when one is recorded.
func recipeObjects(m hostedModel, role string) []registration.RecipeObject {
	objects := []registration.RecipeObject{{Role: role, Store: m.Store, Object: m.Object}}
	if parts := strings.Split(m.Content, ":"); len(parts) >= 2 && parts[0] == "sha256" && packageContentDigest.MatchString(parts[1]) {
		objects = append(objects, registration.RecipeObject{Role: role, Digest: "sha256:" + parts[1]})
	}
	return objects
}

// unhostObjectFromFacet removes every hosted name of store/object from
// facet: each recipe whose main object it is and each --model word that
// names the object, and the
// scoped models once nothing names them. It reports whether facet held the
// object.
func unhostObjectFromFacet(facet *registration.ProviderFacet, store, object string) bool {
	var removed []string
	facet.Recipes = slices.DeleteFunc(slices.Clone(facet.Recipes), func(r registration.ModelRecipe) bool {
		// The recipe's main object is its first store object; a recipe
		// that uses the object as a part stays.
		main := slices.IndexFunc(r.Objects, func(o registration.RecipeObject) bool { return o.Store != "" })
		if main < 0 || r.Objects[main].Store != store || r.Objects[main].Object != object {
			return false
		}
		removed = append(removed, r.Model)
		return true
	})
	suffix := "=" + store + "/" + object
	args := slices.Clone(facet.Arguments)
	for i := 0; i < len(args); {
		switch {
		case args[i] == "--model" && i+1 < len(args) && strings.HasSuffix(args[i+1], suffix):
			removed = append(removed, strings.TrimSuffix(args[i+1], suffix))
			args = slices.Delete(args, i, i+2)
		case strings.HasPrefix(args[i], "--model=") && strings.HasSuffix(args[i], suffix):
			removed = append(removed, strings.TrimSuffix(strings.TrimPrefix(args[i], "--model="), suffix))
			args = slices.Delete(args, i, i+1)
		default:
			i++
		}
	}
	if len(removed) == 0 {
		return false
	}
	facet.Arguments = args
	dropUnboundContentPins(facet)
	// Every name the object went by leaves the scoped models once nothing
	// still hosts it.
	hosted := packageFacetHosted(*facet)
	facet.Models = slices.DeleteFunc(slices.Clone(facet.Models), func(m registration.ScopedModel) bool {
		return slices.Contains(removed, m.Model) && !slices.ContainsFunc(hosted, func(h hostedModel) bool { return h.Name == m.Model })
	})
	return true
}

// modelWordObject is the STORE/OBJECT of a --model NAME=STORE/OBJECT value
// and contentWordObject that of a --model-content STORE/OBJECT=PIN value.
func modelWordObject(value string) string {
	_, object, _ := strings.Cut(value, "=")
	return object
}

func contentWordObject(value string) string {
	object, _, _ := strings.Cut(value, "=")
	return object
}

// dropUnboundContentPins removes each --model-content word, in either
// spelling, whose object no --model word names: the model server refuses a
// line that pins an object it does not host. It answers how many it
// removed.
func dropUnboundContentPins(facet *registration.ProviderFacet) int {
	args := facet.Arguments
	named := map[string]bool{}
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == argModel && i+1 < len(args):
			named[modelWordObject(args[i+1])] = true
			i++
		case strings.HasPrefix(args[i], argModel+"="):
			named[modelWordObject(strings.TrimPrefix(args[i], argModel+"="))] = true
		}
	}
	var kept []string
	dropped := 0
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == argModelContent && i+1 < len(args):
			if !named[contentWordObject(args[i+1])] {
				dropped++
			} else {
				kept = append(kept, args[i], args[i+1])
			}
			i++
		case strings.HasPrefix(args[i], argModelContent+"="):
			if !named[contentWordObject(strings.TrimPrefix(args[i], argModelContent+"="))] {
				dropped++
			} else {
				kept = append(kept, args[i])
			}
		default:
			kept = append(kept, args[i])
		}
	}
	if dropped > 0 {
		facet.Arguments = kept
	}
	return dropped
}

// packageReconcileTarget is the installed facet automatic hosting edits.
// One facet that takes models a person adds in one of formats is the target. Among several,
// the one facet that already hosts models keeps automatic hosting; with
// none or several hosting, no facet is the target and one log line says
// so. found is false when no installed facet takes added models. The
// target's off is true while the person has it switched off.
func packageReconcileTarget(ctx context.Context, s *applicationV3Registrations, entries map[string]applicationV3Registration, disabled map[string]bool, formats []string) (target packageFacet, ok, found bool, err error) {
	keys := slices.Sorted(maps.Keys(s.programs))
	keys = append(keys, slices.Sorted(maps.Keys(s.legacyPrograms))...)
	var records []registration.Registration
	for _, key := range keys {
		record, ok := s.programRecord(key)
		if !ok || record.State != registration.StateEnabled || !installedRegistration(record) {
			continue
		}
		spec, err := s.programSpec(ctx, key, entries)
		if err != nil {
			return packageFacet{}, false, false, err
		}
		record.Spec = spec
		records = append(records, record)
	}
	candidates := packageFacets(records, "", packageHostModality, readsOneOf(formats))
	if len(candidates) == 0 {
		return packageFacet{}, false, false, nil
	}
	if len(candidates) > 1 {
		hosting := slices.DeleteFunc(slices.Clone(candidates), func(c packageFacet) bool { return len(packageFacetHosted(c.provider())) == 0 })
		if len(hosting) != 1 {
			log.Printf("engine packages: %d installed packages take added chat models and %d of them host models; automatic hosting edits none of them", len(candidates), len(hosting))
			return packageFacet{}, false, true, nil
		}
		candidates = hosting
	}
	target = candidates[0]
	name := target.provider().Name
	condition := s.programFacetConditions[target.record.Key][registration.FacetReference{Kind: registration.FacetKindProvider, Name: name}]
	target.off = disabled[name] || condition.Disabled || condition.Pending
	return target, true, true, nil
}

// reconcilePackageModels brings the hosted models of the installed package
// that takes added models in step with the inventory, with the runtime's own
// standing. It writes nothing while busy reports the package holding its
// card, and nothing when no single enabled package takes models. found is
// false when no such package is installed. It answers what it wrote, for
// the report.
func (p *runtimeProviders) reconcilePackageModels(ctx context.Context, composed storageservice.ComposedInventory, busy func(program, resource string) bool) (wrote string, found bool, err error) {
	if p.registrationDirectory == nil {
		return "", false, nil
	}
	d := p.registrationDirectory()
	if d == nil {
		return "", false, nil
	}
	disabled, _, err := p.disabledDeclarations()
	if err != nil {
		return "", false, fmt.Errorf("the turned-off names: %w", err)
	}
	removed, _, err := p.modelHostRemovals()
	if err != nil {
		return "", false, fmt.Errorf("model host removals: %w", err)
	}
	complete, discovered := discoveredModels(composed, p)
	listed := listedObjects(composed)
	// The formats a target may read: GGUF, as before any other format was
	// discovered, and each format a found chat model has.
	formats := []string{"gguf"}
	for _, m := range discovered {
		if !slices.Contains(formats, m.Format) {
			formats = append(formats, m.Format)
		}
	}
	var programs []string
	reconcile := func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		wrote, found, programs = "", false, nil
		target, ok, any, err := packageReconcileTarget(ctx, s, entries, disabled, formats)
		found = any
		if err != nil || !ok {
			return packageUnchanged, err
		}
		if target.off {
			return packageUnchanged, nil
		}
		facet := target.provider()
		repaired := cloneProviderFacet(facet)
		unbound := dropUnboundContentPins(&repaired)
		current := packageFacetHosted(facet)
		// A file another recipe of the facet names, as a held offer's
		// part, is no added model of its own. An offer's recipe names each
		// file's digest; an entry without one is an added model, and its
		// file stays among the found ones.
		hosted := hostedByID(current, composed)
		// A found model goes to the part of the target that reads its format;
		// one whose format the target reads in no part is not offered.
		roles := map[string]string{}
		found := slices.DeleteFunc(slices.Clone(discovered), func(m discoveredModel) bool {
			role, reads := addedFilePart(target.record.Spec.Program, readsFormat(m.Format))
			if !reads {
				return true
			}
			roles[m.Store+"/"+m.Object] = role
			return recipeNamesObject(facet, m.Store, m.Object, m.Digest) && !slices.ContainsFunc(hosted, func(h hostedModel) bool {
				return h.Content == "" && h.Store == m.Store && h.Object == m.Object
			})
		})
		next := reconcileHosted(plainHostedNames(hosted, discovered), complete, found, removed, listed)
		if unbound == 0 && (len(next) == 0 || sameHosted(current, next)) {
			return packageUnchanged, nil
		}
		if len(next) == 0 {
			next = current
		}
		settings, _ := readServeArguments(facet.Arguments)
		if busy != nil && busy(target.record.Spec.Program, ResourceCard(settings.cardNumber())) {
			return packageUnchanged, nil
		}
		spec, err := cloneRegistrationSpec(target.record.Spec)
		if err != nil {
			return registration.Change{}, err
		}
		edited := repaired
		if unbound > 0 {
			log.Printf("engine packages: %d content pins of %s named no hosted model and were removed", unbound, facet.Name)
		}
		same := func(a, b hostedModel) bool { return a.Store == b.Store && a.Object == b.Object && a.Name == b.Name }
		for _, m := range current {
			if !slices.ContainsFunc(next, func(o hostedModel) bool { return same(o, m) }) {
				for unhostObjectFromFacet(&edited, m.Store, m.Object) {
				}
			}
		}
		// A model is added only while the registration stays within the
		// contract's bounds; the models already hosted stay.
		engine := facet.Engines[0].ID
		left := 0
		for _, m := range next {
			if slices.ContainsFunc(packageFacetHosted(edited), func(o hostedModel) bool { return same(o, m) }) {
				continue
			}
			trial := edited
			role := target.role
			if r, ok := roles[m.Store+"/"+m.Object]; ok {
				role = r
			}
			hostModelInFacet(&trial, engine, m.Name, recipeObjects(m, role)...)
			spec.Providers[target.facet] = trial
			if registrationSpecValid(*spec) != "" {
				left++
				continue
			}
			edited = trial
		}
		spec.Providers[target.facet] = edited
		if left > 0 {
			log.Printf("engine packages: %d chat models in the stores are left out of %s; its registration holds no more", left, facet.Name)
		}
		hosted = packageFacetHosted(edited)
		if unbound == 0 && sameHosted(current, hosted) {
			return packageUnchanged, nil
		}
		if reason := registrationSpecValid(*spec); reason != "" {
			return registration.Change{}, fmt.Errorf("the package's registration: invalid %s", reason)
		}
		record, ok := s.programRecord(target.record.Key)
		if !ok {
			return packageUnchanged, nil
		}
		revision, err := applicationToken()
		if err != nil {
			return registration.Change{}, err
		}
		s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
		if approval, ok := s.programApprovals[target.record.Key]; ok && approval.Revision == record.Revision {
			s.programApprovals = maps.Clone(s.programApprovals)
			approval.Revision = revision
			s.programApprovals[target.record.Key] = approval
		}
		record.Revision = revision
		s.keepProgramShape(target.record.Key, record, *spec)
		programs = []string{target.record.Key}
		wrote = hostedChange(current, hosted)
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	}
	p.awaitHostWritesPublished(ctx)
	if !d.programRegistrationEditWrites(ctx, reconcile) {
		return "", found, nil
	}
	// The program the read found edited keeps its host permits while the
	// edit changes only its hosted models.
	out := d.editProgramRegistrationWithEffects(ctx, nil, programRegistrationEffects{hostCarryKeys: slices.Clone(programs)}, reconcile)
	if out.Outcome == registration.OutcomeApplied {
		p.refreshProgramRegistrations(ctx)
		return wrote, true, nil
	}
	if out != packageUnchanged {
		return "", found, fmt.Errorf("the package's hosted models: %s %s", out.Outcome, out.Reason)
	}
	return "", found, nil
}
