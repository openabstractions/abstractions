package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"

	router "github.com/openabstractions/abstraction-router/go"
	"github.com/openabstractions/abstractions/mcp-gateway/product"

	modelwire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// releasedVideoRecipe is the video offer of the default video package
// named name as a recipe: its title, its launch need, its files and
// its measured times. Catalogue rank owns which names a FitRecipes caller
// can ask about.
func releasedVideoRecipe(name string) (modelservice.Recipe, bool) {
	for _, offer := range product.DefaultPackageOffers(router.ProfileVideo) {
		if offer.Model != name || !slices.Contains(offer.Modalities, router.ProfileVideo) {
			continue
		}
		recipe := modelservice.Recipe{Title: offer.Title,
			Files:   make([]modelservice.RecipeFile, 0, len(offer.Files)),
			Presets: make([]modelservice.RecipePreset, 0, len(offer.Timings))}
		recipe.NeedBytes = product.OfferNeed(offer)
		for _, file := range offer.Files {
			recipe.Files = append(recipe.Files, modelservice.RecipeFile{Digest: file.Artifact.Digest, Size: file.Artifact.Size})
		}
		for _, measured := range offer.Timings {
			var width, height int64
			if _, err := fmt.Sscanf(measured.Size, "%dx%d", &width, &height); err != nil {
				log.Printf("model catalogue: the %s offer's measured size %q does not read: %v", name, measured.Size, err)
				continue
			}
			recipe.Presets = append(recipe.Presets, modelservice.RecipePreset{
				Shape:   modelservice.RecipeShape{Width: width, Height: height, Frames: int64(measured.Frames)},
				Seconds: measured.Seconds,
			})
		}
		return recipe, true
	}
	return modelservice.Recipe{}, false
}

// videoRecipeRank names the video recipe FitRecipes ranks: the first video
// offer of the package whose default_for names video, under that package's
// version. Other uses rank none.
func videoRecipeRank(_ context.Context, use modelwire.CatalogUse) (string, []string) {
	if use != modelwire.CatalogUseVideo {
		return "", nil
	}
	name, version, _, ok := modelhost.DefaultPackage(router.ProfileVideo)
	if !ok {
		return "", nil
	}
	offer, ok := product.FirstOfferOf(router.ProfileVideo)
	if !ok {
		return "", nil
	}
	return modelservice.CatalogVersion(name, version), []string{offer.Model}
}

// recipeCatalogue uses the same accepted source roster as Storage inventory.
// FitRecipes supplies only release recipe members after its Router right check.
// Raw inventory is held here and discarded once the requested bits are known.
func recipeCatalogue(sources storageservice.Sources) modelservice.RecipeSources {
	return modelservice.RecipeSources{
		Rank:   videoRecipeRank,
		Lookup: releasedVideoRecipe,
		Present: func(ctx context.Context, pins []string) (map[string]bool, error) {
			inventory, err := storageservice.Compose(ctx, sources(ctx))
			if err != nil {
				return nil, err
			}
			if len(inventory.Incomplete) != 0 {
				return nil, errors.New("model catalogue: Storage inventory unavailable")
			}
			return inventoryRecipeMembers(inventory, pins), nil
		},
	}
}

// inventoryRecipeMembers applies the Find evidence to the exact requested
// digests. A manifest entry can name a stored object. A submanifest reference,
// partial object or dangling reference supplies no file evidence.
func inventoryRecipeMembers(inventory storageservice.ComposedInventory, pins []string) map[string]bool {
	wanted := make(map[string]bool, len(pins))
	for _, pin := range pins {
		wanted[pin] = true
	}
	present := make(map[string]bool, len(pins))
	note := func(digest string, evidence content.Evidence) {
		if wanted[digest] && (evidence == content.EvidenceHashed || evidence == content.EvidenceNamed) {
			present[digest] = true
		}
	}
	for _, row := range inventory.Objects {
		if !row.Object.Partial {
			note(row.Object.Digest, row.Object.Evidence)
		}
	}
	for _, row := range inventory.Manifests {
		for _, entry := range row.Manifest.Entries {
			if entry.Manifest == "" {
				note(entry.Digest, entry.Evidence)
			}
		}
	}
	return present
}
