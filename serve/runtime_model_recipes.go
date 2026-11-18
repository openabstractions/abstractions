package main

import (
	"context"
	"errors"
	router "github.com/openabstractions/abstraction-router/go"

	modelservice "github.com/openabstractions/abstraction-model/go/service"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// releasedVideoRecipe adapts ModelHost's reviewed set without reading its
// placement or contacting the provider. Catalogue rank owns which names a
// FitRecipes caller can ask about.
func releasedVideoRecipe(name string) (modelservice.Recipe, bool) {
	set, ok := modelhost.ModelSetFor(router.ProfileVideo, name)
	if !ok {
		return modelservice.Recipe{}, false
	}
	recipe := modelservice.Recipe{
		Title: set.Title, NeedBytes: set.PeakBytes,
		Files:   make([]modelservice.RecipeFile, 0, len(set.Files)),
		Presets: make([]modelservice.RecipePreset, 0, len(set.Timings)),
	}
	for _, file := range set.Files {
		recipe.Files = append(recipe.Files, modelservice.RecipeFile{Digest: "sha256:" + file.SHA256, Size: file.Size})
	}
	for _, measured := range set.Timings {
		recipe.Presets = append(recipe.Presets, modelservice.RecipePreset{
			Shape:   modelservice.RecipeShape{Width: int64(measured.Width), Height: int64(measured.Height), Frames: int64(measured.Frames)},
			Seconds: measured.Seconds,
		})
	}
	return recipe, true
}

// recipeCatalogue uses the same accepted source roster as Storage inventory.
// FitRecipes supplies only release recipe members after its Router right check.
// Raw inventory is held here and discarded once the requested bits are known.
func recipeCatalogue(sources storageservice.Sources) modelservice.RecipeSources {
	return modelservice.RecipeSources{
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
