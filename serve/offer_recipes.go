package main

import (
	"context"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"slices"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	reviewed "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// offerRecipe is the recipe an engine package's offer states for one of its
// modalities: the model, the engine, the modality and each file by role and
// digest. An offer grants nothing; the recipe names files only.
func offerRecipe(offer registration.ModelOffer, modality string) registration.ModelRecipe {
	recipe := registration.ModelRecipe{Model: offer.Model, Engine: offer.Engine, Modalities: []string{modality}}
	for _, file := range offer.Files {
		recipe.Objects = append(recipe.Objects, registration.RecipeObject{Role: file.Role, Digest: file.Artifact.Digest})
	}
	return recipe
}

// packageSets are the model sets of the engine package whose engines.tsv id
// is id: the installed package's own, else the engine catalogue's copy for
// a host whose installed offers file is not proven, so a model it already
// declares keeps its files. Tests replace it.
var packageSets = func(id string) []registration.ModelOffer {
	if offers := product.EngineOffers(context.Background(), id); len(offers) != 0 {
		return product.EngineSets(context.Background(), id)
	}
	return product.CatalogEngineSets(id)
}

// packageEngineIDs are the engine IDs the catalogued manifest of package id
// lists. Tests replace it.
var packageEngineIDs = func(id string) []string {
	manifest, ok := product.CatalogEnginePackage(id)
	if !ok {
		return nil
	}
	return manifest.EngineIDs
}

// packageRecipe is the recipe of model under modality that package id
// offers, when one of its sets names that model with exactly that modality
// and an engine the package's manifest lists.
func packageRecipe(id, model, modality string) (registration.ModelRecipe, bool) {
	engines := packageEngineIDs(id)
	for _, set := range packageSets(id) {
		if set.Model != model || !slices.Equal(set.Modalities, []string{modality}) || !slices.Contains(engines, set.Engine) {
			continue
		}
		return offerRecipe(set, modality), true
	}
	return registration.ModelRecipe{}, false
}

// enginePackagePrograms are the provider program each engine package
// installs in the core's tools folder, by engines.tsv id. Tests replace it.
var enginePackagePrograms = func() map[string]string {
	programs := map[string]string{}
	for id, installer := range product.EngineInstallers() {
		if installer.Program != "" {
			programs[id] = installer.Program
		}
	}
	return programs
}

// offerPackage is the catalogued engine package whose offers become
// recipes for the declaration: the declaration's program is the program of
// an installed package root with product standing under the declaration's
// name, and that package's manifest lists an engine ID the catalogued
// package provides. Only that package's offers become recipes for the
// declaration.
func (p *runtimeProviders) offerPackage(_ context.Context, file providerFile) (string, bool) {
	if p.installation == "" {
		return "", false
	}
	pkg, ok := p.installedPackageOf(file.Declaration.Program)
	if !ok || !p.packageStanding(pkg.Declaration.Program, file.Declaration.Name) {
		return "", false
	}
	for _, engineID := range packageRootEngineIDs(pkg.PackageRoot) {
		if id, ok := catalogPackageForEngine(engineID); ok {
			return id, true
		}
	}
	return "", false
}

// packageRootEngineIDs are the engine IDs an installed package root's
// manifest lists. Tests replace it.
var packageRootEngineIDs = func(root string) []string {
	manifest, err := reviewed.ReadEnginePackage(root)
	if err != nil {
		return nil
	}
	return manifest.EngineIDs
}

// catalogPackageForEngine is the engines.tsv id of the catalogued package
// that provides engineID on this platform. Tests replace it.
var catalogPackageForEngine = func(engineID string) (string, bool) {
	id, _, err := product.CatalogEngineForID(engineID)
	return id, err == nil
}

// projectOfferRecipes gives a host the files of each model it declares that
// an offer of package id names, by role and digest. The router's installed
// rule then lists such a model only while storage holds every one of its
// files by hashed evidence. A model the host's
// registration already gives files keeps them; a model no offer names gets
// none.
func projectOfferRecipes(host *router.Host, id string, models, profiles []string) {
	if host == nil {
		return
	}
	_, byProfile := router.DeclaredModels(models, profiles)
	facet := registration.ProviderFacet{}
	for _, profile := range profiles {
		for _, name := range byProfile[profile] {
			recipe, ok := packageRecipe(id, name, profile)
			if !ok || declaresRecipe(host, recipe.Model) {
				continue
			}
			facet.Recipes = append(facet.Recipes, recipe)
			addEngineFact(&facet, recipe.Engine, host.Engines)
		}
	}
	projectProviderEngineGuide(host, &facet, engineSource(host.BindingID))
}

// addEngineFact names engine among the facet's engines once, unless the
// host already names it. The engine ID is its name.
func addEngineFact(facet *registration.ProviderFacet, engine string, declared []router.Engine) {
	if slices.ContainsFunc(declared, func(e router.Engine) bool { return e.ID == engine }) ||
		slices.ContainsFunc(facet.Engines, func(e registration.EngineFact) bool { return e.ID == engine }) {
		return
	}
	facet.Engines = append(facet.Engines, registration.EngineFact{ID: engine, Name: engine})
}

// declaresRecipe reports whether the host's registration already names
// model's files.
func declaresRecipe(host *router.Host, model string) bool {
	for _, object := range host.EngineObjects {
		for _, engine := range object.Engines {
			if engine.Model == model {
				return true
			}
		}
	}
	return false
}

// setupPictureStore is OA's picture store, the reserved Setup store of OA's
// own picture model folder (local-stores source.SetupPictureStore).
const setupPictureStore = "oa-picture"

// pictureStoreReadIn reports whether this composition read OA's picture
// store: present, answered now and without error. Until a runtime has read
// it, a package host lists what it declares, so an upgrade never hides a
// model the earlier runtime listed before the store's files are known.
func pictureStoreReadIn(composed storageservice.ComposedInventory) bool {
	for _, s := range composed.Stores {
		if s.Name == setupPictureStore && s.Present && len(s.Errors) == 0 {
			return true
		}
	}
	return false
}

// attachPackageRecipes gives the facet the recipe of each model it declares
// that an offer of package id names, unless the facet already gives that
// model files, and names each recipe's engine once.
func attachPackageRecipes(facet *registration.ProviderFacet, id string) {
	for _, model := range facet.Models {
		if slices.ContainsFunc(facet.Recipes, func(recipe registration.ModelRecipe) bool { return recipe.Model == model.Model }) {
			continue
		}
		if recipe, ok := packageRecipe(id, model.Model, model.Modality); ok {
			facet.Recipes = append(facet.Recipes, recipe)
			addEngineFact(facet, recipe.Engine, nil)
		}
	}
}

// carriesOfferRecipe reports whether any provider of spec carries a recipe
// for an engine that a catalogued engine package with a provider program
// lists, whatever the provider's name, program or files. Such a registration
// has its image bytes pinned and rechecked, and the pin holds while it carries
// such a recipe: an engine package update that changes its offers ends no
// pin. It reads only the catalogue compiled into the runtime, so a registry
// edit reads no file.
func carriesOfferRecipe(spec registration.RegistrationSpec) bool {
	engines := offerEngines()
	for _, facet := range spec.Providers {
		for _, recipe := range facet.Recipes {
			if engines[recipe.Engine] != "" {
				return true
			}
		}
	}
	return false
}

// takesOfferPin reports whether a new registration's image is pinned for
// the offer recipes it carries. An unsigned image is pinned for any recipe
// of a package's engine. A signed image is pinned only as the package's own
// provider: under the package's provider name, with a recipe whose files
// are those the package offers in the compiled catalogue or the installed
// package. A signed program of another maker keeps its certificate as the
// proof of its updates and updates in place as it did before.
func takesOfferPin(ctx context.Context, spec registration.RegistrationSpec, unsigned bool) bool {
	engines := offerEngines()
	for _, facet := range spec.Providers {
		for _, recipe := range facet.Recipes {
			id := engines[recipe.Engine]
			if id == "" {
				continue
			}
			if unsigned {
				return true
			}
			if manifest, ok := product.CatalogEnginePackage(id); !ok || facet.Name != manifest.Name || len(recipe.Modalities) != 1 {
				continue
			}
			for _, sets := range [][]registration.ModelOffer{product.CatalogEngineSets(id), product.EngineSets(ctx, id)} {
				for _, set := range sets {
					if set.Model == recipe.Model && set.Engine == recipe.Engine && sameObjects(offerRecipe(set, recipe.Modalities[0]).Objects, recipe.Objects) {
						return true
					}
				}
			}
		}
	}
	return false
}

// sameObjects reports whether two recipes name the same files in any order.
func sameObjects(a, b []registration.RecipeObject) bool {
	if len(a) != len(b) {
		return false
	}
	for _, object := range a {
		if !slices.Contains(b, object) {
			return false
		}
	}
	return true
}

// offerEngines maps each engine ID a catalogued engine package with a
// provider program lists to that package's id.
func offerEngines() map[string]string {
	engines := map[string]string{}
	for id, installer := range product.EngineInstallers() {
		if manifest, ok := product.CatalogEnginePackage(id); ok && installer.Program != "" {
			for _, engine := range manifest.EngineIDs {
				engines[engine] = id
			}
		}
	}
	return engines
}
