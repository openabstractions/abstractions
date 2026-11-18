package main

import (
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The held names a pass keeps are those of every digest any registration's
// recipe names; a registration that cannot be read keeps every name, since
// it may still name a recipe.
func TestHeldNamesStayWhileARegistrationCannotBeRead(t *testing.T) {
	key := "0123456789abcdef" + strings.Repeat("0", 48)
	digest := "sha256:" + key
	s := &applicationV3Registrations{
		dir: t.TempDir(),
		programs: map[string]registration.Registration{"a": {Spec: registration.RegistrationSpec{Providers: []registration.ProviderFacet{{
			Recipes: []registration.ModelRecipe{{Model: "m", Objects: []registration.RecipeObject{{Role: "weights", Digest: digest}}}}}}}}},
		legacyPrograms: map[string]registration.Registration{"b": {}},
	}
	keep := recipeKeepAll(t.Context(), s, nil)
	if !keep[key] || len(keep) != 1 {
		t.Fatalf("keep = %v", keep)
	}
	unreadable := map[string]applicationV3Registration{"x": {FileRevision: "missing"}}
	if keep := recipeKeepAll(t.Context(), s, unreadable); keep != nil {
		t.Fatalf("a pass that could not read a registration keeps only %v", keep)
	}
}
