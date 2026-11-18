package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A model a package offers becomes one of its provider's hosted models once
// the stores hold every file of the offer by hashed digest: the facet gets
// the offer's scoped model for each modality and one recipe naming each
// file by role with its digest and with the store object that holds it. A
// file that leaves takes its store object along; the digest objects stay,
// and the router lists the model only while every digest is held. The
// provider reads its recipes through ObserveOwn.

// heldFile is where the stores hold one file by hashed digest.
type heldFile struct{ store, object string }

// hashedFiles maps each digest held by hashing to the first file that
// holds it under its own locator: a manifest's one entry under the manifest
// id, an entry of a many-file manifest under the entry's locator, a bare
// object under its locator. The composition comes first, then also, what the
// runtime's own stores hold beside it; a bare object of also that names no
// object ID is held under its digest. A holding with no locator is skipped.
func hashedFiles(composed storageservice.ComposedInventory, also []router.HeldObject) map[string]heldFile {
	out := map[string]heldFile{}
	add := func(digest string, evidence content.Evidence, store, object string) {
		if evidence != content.EvidenceHashed || digest == "" || object == "" {
			return
		}
		if _, seen := out[digest]; !seen {
			out[digest] = heldFile{store, object}
		}
	}
	for _, m := range composed.Manifests {
		for _, e := range m.Manifest.Entries {
			object := e.Locator
			if len(m.Manifest.Entries) == 1 {
				object = m.Manifest.ID
			}
			add(e.Digest, e.Evidence, m.Manifest.Store, object)
		}
	}
	for _, o := range composed.Objects {
		add(o.Object.Digest, o.Object.Evidence, o.Store, o.Object.Locator)
	}
	for _, h := range also {
		object := h.Object
		if object == "" && h.Manifest == "" {
			object = h.Digest
		}
		add(h.Digest, h.Evidence, h.Store, object)
	}
	return out
}

// offerPartRoles maps each role of offer's files to the part of parts it
// fills: the part of that role. One file whose recorded role the manifest
// does not declare, as an earlier models.json named a model's main file,
// fills the first required part. It reports false, with the role, when a
// second such file has no part to fill.
func offerPartRoles(offer registration.ModelOffer, parts []string, required []string) (map[string]string, string, bool) {
	out := map[string]string{}
	unknown := ""
	for _, file := range offer.Files {
		switch {
		case slices.Contains(parts, file.Role):
			out[file.Role] = file.Role
		case unknown == "" && len(required) > 0:
			unknown = file.Role
			out[file.Role] = required[0]
		default:
			return nil, file.Role, false
		}
	}
	return out, "", true
}

// heldFolderUnknownLogged keeps one log line for a pass before the
// download root is known.
var heldFolderUnknownLogged atomic.Bool

// refusedOfferLogged keeps one log line per facet and offer whose roles
// name no part of the package.
var refusedOfferLogged sync.Map

// partlyHeldLogged keeps one log line per facet, offer and set of files
// not held yet.
var partlyHeldLogged sync.Map

// logPartlyHeld writes one line naming the files of offer the stores do not
// hold while they hold at least one other: the set is not offered until
// they arrive.
func logPartlyHeld(facet string, offer registration.ModelOffer, held map[string]heldFile) {
	var missing []string
	have := false
	for _, file := range offer.Files {
		if _, ok := held[file.Artifact.Digest]; ok {
			have = true
		} else {
			missing = append(missing, cmp.Or(file.Name, file.Path, file.Role))
		}
	}
	if !have || len(missing) == 0 {
		return
	}
	key := facet + "\x00" + offer.Model + "\x00" + strings.Join(missing, "\x00")
	if _, seen := partlyHeldLogged.LoadOrStore(key, true); !seen {
		log.Printf("engine packages: %s is not offered by %s yet; this PC does not hold %s", offer.Model, facet, strings.Join(missing, ", "))
	}
}

// heldOfferRecipe is the recipe of offer for its held files: per file a
// digest object, and a store object for each file held. all reports that
// every file is held.
func heldOfferRecipe(offer registration.ModelOffer, roles map[string]string, held map[string]heldFile) (registration.ModelRecipe, bool) {
	recipe := registration.ModelRecipe{Model: offer.Model, Engine: offer.Engine, Modalities: slices.Clone(offer.Modalities)}
	all := true
	for _, file := range offer.Files {
		role := roles[file.Role]
		recipe.Objects = append(recipe.Objects, registration.RecipeObject{Role: role, Digest: file.Artifact.Digest})
		if h, ok := held[file.Artifact.Digest]; ok {
			recipe.Objects = append(recipe.Objects, registration.RecipeObject{Role: role, Store: h.store, Object: h.object})
		} else {
			all = false
		}
	}
	return recipe, all
}

// recipeDigests are the digests a recipe's objects name.
func recipeDigests(recipe registration.ModelRecipe) []string {
	var out []string
	for _, o := range recipe.Objects {
		if o.Digest != "" {
			out = append(out, o.Digest)
		}
	}
	slices.Sort(out)
	return out
}

// applyHeldOffer brings facet's hosted model of offer in step with held. A
// model the person removed, a model the facet names without this offer's
// recipe, and a file the facet already hosts under another name leave the
// facet as it is. It reports whether facet changed.
func applyHeldOffer(facet *registration.ProviderFacet, offer registration.ModelOffer, roles map[string]string, held map[string]heldFile, removed []modelHostRemoval) bool {
	if slices.ContainsFunc(removed, func(r modelHostRemoval) bool { return r.Name == offer.Model }) {
		return false
	}
	next, all := heldOfferRecipe(offer, roles, held)
	at := slices.IndexFunc(facet.Recipes, func(r registration.ModelRecipe) bool { return r.Model == offer.Model })
	if at >= 0 {
		if !slices.Equal(recipeDigests(facet.Recipes[at]), recipeDigests(next)) {
			return false
		}
		if sameObjects(facet.Recipes[at].Objects, next.Objects) {
			return false
		}
		facet.Recipes = slices.Clone(facet.Recipes)
		facet.Recipes[at].Objects = next.Objects
		return true
	}
	if !all || slices.ContainsFunc(facet.Models, func(m registration.ScopedModel) bool { return m.Model == offer.Model }) {
		return false
	}
	for _, o := range next.Objects {
		for _, r := range facet.Recipes {
			if slices.ContainsFunc(r.Objects, func(x registration.RecipeObject) bool {
				return (o.Digest != "" && x.Digest == o.Digest) || (o.Store != "" && x.Store == o.Store && x.Object == o.Object)
			}) {
				return false
			}
		}
		if o.Store != "" && slices.ContainsFunc(packageFacetHosted(*facet), func(h hostedModel) bool { return h.Store == o.Store && h.Object == o.Object }) {
			return false
		}
	}
	facet.Recipes = append(slices.Clone(facet.Recipes), next)
	models := slices.Clone(facet.Models)
	for _, modality := range offer.Modalities {
		scoped := registration.ScopedModel{Modality: modality, Model: offer.Model}
		if !slices.Contains(models, scoped) {
			models = append(models, scoped)
		}
	}
	facet.Models = models
	return true
}

// recipeNamesObject reports whether a recipe of facet names store/object
// or digest.
func recipeNamesObject(facet registration.ProviderFacet, store, object, digest string) bool {
	for _, r := range facet.Recipes {
		if slices.ContainsFunc(r.Objects, func(o registration.RecipeObject) bool {
			return (o.Store == store && o.Object == object) || (digest != "" && o.Digest == digest)
		}) {
			return true
		}
	}
	return false
}

// reconcileHeldOffers makes each held offer of an installed package a hosted
// model of the provider facet that offers it, with the runtime's own
// standing. A facet whose package holds its card is left until the next
// pass. It answers the models it changed, for the report.
func (p *runtimeProviders) reconcileHeldOffers(ctx context.Context, composed storageservice.ComposedInventory, also []router.HeldObject, busy func(program, resource string) bool) (string, error) {
	return p.reconcileHeldOffersAs(ctx, composed, also, busy, false)
}

// addHeldOffers is the held-offer pass while no inventory source is read:
// also alone, what the runtime's own stores hold, hosts an offer that no
// recipe hosts yet. Every other store counts as not known, so the pass
// leaves each recipe it finds as it is and removes no held name.
func (p *runtimeProviders) addHeldOffers(ctx context.Context, also []router.HeldObject, busy func(program, resource string) bool) (string, error) {
	return p.reconcileHeldOffersAs(ctx, storageservice.ComposedInventory{}, also, busy, true)
}

func (p *runtimeProviders) reconcileHeldOffersAs(ctx context.Context, composed storageservice.ComposedInventory, also []router.HeldObject, busy func(program, resource string) bool, addOnly bool) (string, error) {
	if p.registrationDirectory == nil {
		return "", nil
	}
	d := p.registrationDirectory()
	if d == nil {
		return "", nil
	}
	rootOffers := map[string][]registration.ModelOffer{}
	for _, pkg := range p.packageRootOffers() {
		rootOffers[pkg.file.Engine] = append(rootOffers[pkg.file.Engine], pkg.offers...)
	}
	held := hashedFiles(composed, also)
	removed, _, err := p.modelHostRemovals()
	if err != nil {
		return "", fmt.Errorf("model host removals: %w", err)
	}
	var placer heldOfferPlacer
	var plain func(string) (string, bool)
	if p.heldPlacing != nil {
		if root := p.heldFolder(); root == "" {
			if !heldFolderUnknownLogged.Swap(true) {
				log.Printf("engine packages: the held folder is not known yet; downloaded offers are hosted at a later pass")
			}
		} else {
			placer, plain, _ = p.heldPlacing(root)
		}
	}
	var changed, programs []string
	var keep map[string]bool
	reconcile := func(s *applicationV3Registrations, entries map[string]applicationV3Registration) (registration.Change, error) {
		changed, programs, keep = nil, nil, nil
		read := recipeKeepAll(ctx, s, entries)
		offers := map[string][]registration.ModelOffer{}
		for name, list := range rootOffers {
			offers[name] = list
		}
		if rows, err := s.visibleProviderOffers(ctx); err == nil {
			for _, row := range rows {
				if list, err := registration.DecodeProviderOffers(row.Offers); err == nil {
					offers[row.Identity.Key+"\x00"+row.Identity.Facet.Name] = list.Offers
				}
			}
		}
		if len(offers) == 0 && !p.packagesByPath {
			keep = read
			return packageUnchanged, nil
		}
		applied := false
		keys := slices.Sorted(maps.Keys(s.programs))
		keys = append(keys, slices.Sorted(maps.Keys(s.legacyPrograms))...)
		// A model another facet already serves in a modality, such as a
		// set an earlier version's line names, gets no second entry from
		// an offer.
		servedBy := map[string]string{}
		for _, key := range keys {
			record, ok := s.programRecord(key)
			if !ok || record.State != registration.StateEnabled {
				continue
			}
			spec, err := s.programSpec(ctx, key, entries)
			if err != nil {
				return registration.Change{}, err
			}
			for _, facet := range spec.Providers {
				for _, m := range facet.Models {
					if _, seen := servedBy[m.Modality+"\x00"+m.Model]; !seen {
						servedBy[m.Modality+"\x00"+m.Model] = key + "\x00" + facet.Name
					}
				}
			}
		}
		for _, key := range keys {
			record, ok := s.programRecord(key)
			if !ok || record.State != registration.StateEnabled || !installedRegistration(record) && !p.packagesByPath {
				continue
			}
			spec, err := s.programSpec(ctx, key, entries)
			if err != nil {
				return registration.Change{}, err
			}
			manifest, own, engines := packageManifest(spec.Program), []registration.ModelOffer(nil), map[string][]registration.EngineFact(nil)
			if p.packagesByPath {
				manifest, own, engines = byPathPackageOffers(spec.Program)
			}
			if manifest == nil {
				continue
			}
			var parts, required []string
			for _, part := range manifest.Parts {
				parts = append(parts, part.Role)
				if part.Required {
					required = append(required, part.Role)
				}
			}
			edited, err := cloneRegistrationSpec(spec)
			if err != nil {
				return registration.Change{}, err
			}
			wrote := false
			facets := withDeclaredEngines(spec.Providers, engines)
			ownBy := byPathOffersByFacet(facets, own)
			for i, facet := range facets {
				list := append(slices.Clone(offers[facet.Name]), offers[key+"\x00"+facet.Name]...)
				list = append(list, ownBy[facet.Name]...)
				if len(list) == 0 {
					continue
				}
				settings, _ := readServeArguments(facet.Arguments)
				if busy != nil && busy(spec.Program, ResourceCard(settings.cardNumber())) {
					continue
				}
				next := cloneProviderFacet(facet)
				for _, offer := range list {
					if !slices.ContainsFunc(next.Engines, func(e registration.EngineFact) bool { return e.ID == offer.Engine }) {
						continue
					}
					roles, role, ok := offerPartRoles(offer, parts, required)
					if !ok {
						if _, seen := refusedOfferLogged.LoadOrStore(facet.Name+"\x00"+offer.Model, true); !seen {
							log.Printf("engine packages: %s offers %s with the part %q, which its manifest does not declare; the model is not hosted from its offer", facet.Name, offer.Model, role)
						}
						continue
					}
					if slices.ContainsFunc(removed, func(r modelHostRemoval) bool { return r.Name == offer.Model }) {
						continue
					}
					if !slices.ContainsFunc(next.Recipes, func(r registration.ModelRecipe) bool { return r.Model == offer.Model }) &&
						servedElsewhere(servedBy, offer, key+"\x00"+facet.Name) {
						continue
					}
					trial := cloneProviderFacet(next)
					if addOnly && slices.ContainsFunc(next.Recipes, func(r registration.ModelRecipe) bool { return r.Model == offer.Model }) {
						continue
					}
					placed := placedHeld(held, offer, placer, plain)
					logPartlyHeld(facet.Name, offer, placed)
					if !applyHeldOffer(&trial, offer, roles, placed, removed) {
						continue
					}
					edited.Providers[i] = trial
					if reason := registrationSpecValid(*edited); reason != "" {
						edited.Providers[i] = next
						log.Printf("engine packages: %s is not hosted by %s; its registration holds no more (%s)", offer.Model, facet.Name, reason)
						continue
					}
					next = trial
					changed = append(changed, offer.Model)
					wrote = true
				}
				edited.Providers[i] = next
			}
			if !wrote {
				continue
			}
			if read != nil {
				recipeKeep(read, *edited)
			}
			revision, err := applicationToken()
			if err != nil {
				return registration.Change{}, err
			}
			s.programs, s.legacyPrograms = maps.Clone(s.programs), maps.Clone(s.legacyPrograms)
			if approval, ok := s.programApprovals[key]; ok && approval.Revision == record.Revision {
				s.programApprovals = maps.Clone(s.programApprovals)
				approval.Revision = revision
				s.programApprovals[key] = approval
			}
			record.Revision = revision
			s.keepProgramShape(key, record, *edited)
			programs = append(programs, key)
			applied = true
		}
		keep = read
		if !applied {
			return packageUnchanged, nil
		}
		return registration.Change{Outcome: registration.OutcomeApplied}, nil
	}
	out := packageUnchanged
	p.awaitHostWritesPublished(ctx)
	if d.programRegistrationEditWrites(ctx, reconcile) {
		// The programs the read found edited keep their host permits
		// while the edit changes only their models and recipes.
		out = d.editProgramRegistrationWithEffects(ctx, nil, programRegistrationEffects{hostCarryKeys: slices.Clone(programs)}, reconcile)
	}
	// Held names leave only after a pass that read every registration and
	// its recipes; a pass that could not read one removes nothing.
	if keep != nil && (out == packageUnchanged || out.Outcome == registration.OutcomeApplied) {
		if placer != nil && !addOnly {
			placer.sweep(keep)
		}
	}
	if out.Outcome == registration.OutcomeApplied {
		p.refreshProgramRegistrations(ctx)
		return "offers held: " + fmt.Sprint(changed), nil
	}
	if out != packageUnchanged {
		return "", fmt.Errorf("the packages' offered models: %s %s", out.Outcome, out.Reason)
	}
	return "", nil
}

// offerTitle is the title an installed package's offer gives family, or ""
// when no offer names it. The router names a hosted model's family by its
// model name or by the stem of its file, so either names the offer. A title
// is display data and grants nothing.
func (p *runtimeProviders) offerTitle(family string) string {
	if p == nil || family == "" {
		return ""
	}
	for _, pkg := range p.packageRootOffers() {
		for _, offer := range pkg.offers {
			if offer.Title == "" {
				continue
			}
			if offer.Model == family || slices.ContainsFunc(offer.Files, func(f registration.OfferFile) bool {
				return strings.TrimSuffix(f.Name, filepath.Ext(f.Name)) == family
			}) {
				return offer.Title
			}
		}
	}
	return ""
}

// familyTitles is lookup with the titles of the installed packages'
// offers before it: a hosted offer reads as its offer names it.
func (p *runtimeProviders) familyTitles(lookup func(string) string) func(string) string {
	return func(family string) string {
		if title := p.offerTitle(family); title != "" {
			return title
		}
		return lookup(family)
	}
}

// servedElsewhere reports an offer whose model another facet than owner
// already serves in each of its modalities.
func servedElsewhere(servedBy map[string]string, offer registration.ModelOffer, owner string) bool {
	if len(offer.Modalities) == 0 {
		return false
	}
	for _, modality := range offer.Modalities {
		by, ok := servedBy[modality+"\x00"+offer.Model]
		if !ok || by == owner {
			return false
		}
	}
	return true
}

// byPathPackageOffers is the manifest, the models.json offers and the
// engines of each provider declaration.json declares, of the package root
// holding program, on engine check's own runtime, which serves a package by
// path: the root is the nearest folder above program with a
// declaration.json, and only when that declaration names program, the root
// the check serves. The declaration engine check writes for a provider
// names no engine, and an offer's recipe names one of its facet's. Nil when
// no such root holds a declaration of program and a manifest that decodes;
// an offers file that is missing or unreadable gives none.
func byPathPackageOffers(program string) (*engine.EngineManifest, []registration.ModelOffer, map[string][]registration.EngineFact) {
	if program == "" || !filepath.IsAbs(program) {
		return nil, nil, nil
	}
	root := filepath.Dir(filepath.Clean(program))
	for !isPackageRoot(root) {
		parent := filepath.Dir(root)
		if parent == root {
			return nil, nil, nil
		}
		root = parent
	}
	declared, err := readInstalledOffersFile(filepath.Join(root, packageDeclarationFile))
	if err != nil {
		return nil, nil, nil
	}
	spec, err := registration.DecodeRegistrationSpec(declared)
	if err != nil {
		return nil, nil, nil
	}
	if own, err := packageRootProgram(root, spec.Program); err != nil || !identity.SamePathName(own, program) {
		return nil, nil, nil
	}
	m, err := readRootManifest(root)
	if err != nil {
		log.Printf("engine packages: %s: %v", root, err)
		return nil, nil, nil
	}
	engines := map[string][]registration.EngineFact{}
	for _, facet := range spec.Providers {
		engines[facet.Name] = facet.Engines
	}
	raw, err := readInstalledOffersFile(filepath.Join(root, packageOffersFile))
	if err != nil {
		return m, nil, engines
	}
	offers, err := decodePackageOffers(raw)
	if err != nil {
		log.Printf("engine packages: %s offers nothing: %v", filepath.Join(root, packageOffersFile), err)
	}
	return m, offers, engines
}

// withDeclaredEngines is facets, each with the engines engines names for it
// added; facets itself when engines names none.
func withDeclaredEngines(facets []registration.ProviderFacet, engines map[string][]registration.EngineFact) []registration.ProviderFacet {
	if len(engines) == 0 {
		return facets
	}
	out := make([]registration.ProviderFacet, len(facets))
	for i, facet := range facets {
		out[i] = cloneProviderFacet(facet)
		for _, e := range engines[facet.Name] {
			if !slices.ContainsFunc(out[i].Engines, func(have registration.EngineFact) bool { return have.ID == e.ID }) {
				out[i].Engines = append(out[i].Engines, e)
			}
		}
	}
	return out
}

// byPathOffersByFacet gives each offer to the first facet of facets whose
// engines and modalities take it, as packageRootOffers does for an
// installed root.
func byPathOffersByFacet(facets []registration.ProviderFacet, offers []registration.ModelOffer) map[string][]registration.ModelOffer {
	out := map[string][]registration.ModelOffer{}
	for _, offer := range offers {
		for i := range facets {
			if validProviderOffers(&facets[i], append(slices.Clone(out[facets[i].Name]), offer)) {
				out[facets[i].Name] = append(out[facets[i].Name], offer)
				break
			}
		}
	}
	return out
}
