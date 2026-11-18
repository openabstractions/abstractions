package main

import (
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// An object a recipe and a --model word name under two names leaves the
// facet with both names' scoped models.
func TestUnhostTakesEveryNameOfTheObject(t *testing.T) {
	facet := registration.ProviderFacet{
		Arguments: []string{"serve", "--model", "chat-b=models/obj", "--model", "keep=models/other"},
		Recipes:   []registration.ModelRecipe{{Model: "chat-a", Objects: []registration.RecipeObject{{Role: "model", Store: "models", Object: "obj"}}}},
		Models:    []registration.ScopedModel{{Model: "chat-a"}, {Model: "chat-b"}, {Model: "keep"}},
	}
	if !unhostObjectFromFacet(&facet, "models", "obj") {
		t.Fatal("the facet held the object")
	}
	var names []string
	for _, m := range facet.Models {
		names = append(names, m.Model)
	}
	if !slices.Equal(names, []string{"keep"}) {
		t.Fatalf("scoped models after unhost: %v", names)
	}
}

// A package recipe that uses the object as a part stays when the object is
// unhosted; only the recipe whose main object it is goes.
func TestUnhostKeepsARecipeThatUsesTheObjectAsAPart(t *testing.T) {
	facet := registration.ProviderFacet{
		Recipes: []registration.ModelRecipe{
			{Model: "encoder", Objects: []registration.RecipeObject{{Role: "model", Store: "models", Object: "encoder"}}},
			{Model: "picture", Objects: []registration.RecipeObject{{Role: "model", Store: "models", Object: "unet"}, {Role: "text_encoder", Store: "models", Object: "encoder"}}},
		},
		Models: []registration.ScopedModel{{Model: "encoder"}, {Model: "picture"}},
	}
	if !unhostObjectFromFacet(&facet, "models", "encoder") {
		t.Fatal("the facet held the object")
	}
	if len(facet.Recipes) != 1 || facet.Recipes[0].Model != "picture" {
		t.Fatalf("recipes after unhost: %+v", facet.Recipes)
	}
	if !slices.Contains(facet.Models, registration.ScopedModel{Model: "picture"}) {
		t.Fatalf("scoped models after unhost: %+v", facet.Models)
	}
}
