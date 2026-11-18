package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// pyTorchRecipesGolden holds the recipes the core's PyTorch table yielded
// for every catalogued set before the table left the core.
const pyTorchRecipesGolden = "testdata/offer-recipes/pytorch.golden.json"

func TestPyTorchTableRecipesGolden(t *testing.T) {
	var got []any
	for _, set := range product.CatalogEngineSets("pytorch") {
		for _, modality := range set.Modalities {
			recipe, ok := packageRecipe("pytorch", set.Model, modality)
			if !ok {
				t.Fatalf("no recipe for %s %s", set.Model, modality)
			}
			got = append(got, recipe)
		}
	}
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	if os.Getenv("OA_WRITE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(pyTorchRecipesGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pyTorchRecipesGolden, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(pyTorchRecipesGolden)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(encoded) {
		t.Fatalf("recipes differ from the golden capture:\n%s", encoded)
	}
}
