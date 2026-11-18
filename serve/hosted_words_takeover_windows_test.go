//go:build windows

package main

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
)

// withoutWordPairs is args less each listed word and the value after it.
func withoutWordPairs(args []string, words ...string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if slices.Contains(words, args[i]) && i+1 < len(args) {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// withoutWordValue is args less the one word followed by value.
func withoutWordValue(args []string, word, value string) []string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == word && args[i+1] == value {
			return append(slices.Clone(args[:i]), args[i+2:]...)
		}
	}
	return args
}

// TestTakeoverMovesHostedWords takes over the 0.9.0 and .23 golden model
// host lines, once with the recipes they recorded and once with only the
// words. The --model and --model-content words leave the line, the recipes
// hold each model by its store object with a pinned SHA-256 beside it, and every other
// word stays in order. `models unhost` then needs only the recipe.
func TestTakeoverMovesHostedWords(t *testing.T) {
	const pin = "sha256:" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	withPin := func(text string) string { return strings.ReplaceAll(text, "sha256:aa", pin) }
	// wordsOnly empties the recorded models and recipes in the record's own
	// field order.
	wordsOnly := func(text string) string {
		text = regexp.MustCompile(`(?s)"models": \[.*?\],(\s*"required_extensions")`).ReplaceAllString(text, `"models": [],$1`)
		return regexp.MustCompile(`(?s)"recipes": \[.*?\],(\s*"config_keys")`).ReplaceAllString(text, `"recipes": [],$1`)
	}
	for _, record := range []string{"modelhost-waiting-0.9.0.json", "modelhost-waiting-0.9.1-23.json", "modelhost-waiting-0.9.1-24.json"} {
		for _, variant := range []struct {
			name   string
			adjust []func(string) string
		}{{"recipes", []func(string) string{withPin}}, {"words", []func(string) string{withPin, wordsOnly}}} {
			t.Run(record+"/"+variant.name, func(t *testing.T) {
				c := newCarriedTakeover(t, record, true, variant.adjust...)
				if !c.p.takePackageNamesOver(t.Context()) {
					t.Fatal("the package did not take the model host over")
				}
				row, ok := programRegistrationNow(c.run.d, identity.NormalizeSubjectProgram(c.program))
				if !ok || len(row.Spec.Providers) != 1 {
					t.Fatalf("no registration at the package's program: %+v", row)
				}
				got := row.Spec.Providers[0]
				// The package's program serves its own engine from its own
				// state folder: the old host's engine, device, residency and
				// state words leave with the hosted models.
				want := append([]string{"serve", "--endpoint", "{endpoint}"}, withoutWordPairs(c.before.Arguments[3:],
					"--model", "--model-content", "--engine", "--resource", "--residency", "--state")...)
				if !slices.Equal(got.Arguments, want) {
					t.Fatalf("arguments after the takeover:\n%q\nwant\n%q", got.Arguments, want)
				}
				objects := map[string][]registration.RecipeObject{}
				for _, r := range got.Recipes {
					objects[r.Model] = r.Objects
				}
				if !slices.Equal(objects["qwen"], []registration.RecipeObject{{Role: "model", Store: "models", Object: "obj-qwen"}, {Role: "model", Digest: pin}}) ||
					!slices.Equal(objects["gemma"], []registration.RecipeObject{{Role: "model", Store: "models", Object: "obj-gemma"}}) || len(objects) != 2 {
					t.Fatalf("recipes after the takeover: %+v", got.Recipes)
				}
				for _, name := range []string{"qwen", "gemma"} {
					if !slices.ContainsFunc(got.Models, func(m registration.ScopedModel) bool { return m.Model == name && m.Modality == "chat" }) {
						t.Fatalf("%s is not a chat model: %+v", name, got.Models)
					}
				}
			})
		}
	}
}
