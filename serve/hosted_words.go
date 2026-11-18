package main

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// hostedWordRow is one row of moved_options.json's hosted_words: a word an
// earlier model host line carried for a hosted model, how its value splits
// and the modality of the model it names. split is three tokens among
// {name}, {store}, {object} and {content} joined by single separators; the
// separator before {content} is the last one in the value, every other the
// first.
type hostedWordRow struct {
	Word     string `json:"word"`
	Split    string `json:"split"`
	Modality string `json:"modality"`
}

var hostedWordToken = regexp.MustCompile(`\{(name|store|object|content)\}`)

// splitHostedWord splits value by row's split into its tokens, false when the
// value does not hold every token.
func (row hostedWordRow) splitValue(value string) (map[string]string, bool) {
	tokens := hostedWordToken.FindAllStringSubmatchIndex(row.Split, -1)
	if len(tokens) == 0 || tokens[0][0] != 0 || tokens[len(tokens)-1][1] != len(row.Split) {
		return nil, false
	}
	out := map[string]string{}
	rest := value
	for i, t := range tokens {
		name := row.Split[t[2]:t[3]]
		if i == len(tokens)-1 {
			out[name] = rest
			break
		}
		sep := row.Split[t[1]:tokens[i+1][0]]
		if sep == "" {
			return nil, false
		}
		at := strings.Index(rest, sep)
		if row.Split[tokens[i+1][2]:tokens[i+1][3]] == "content" {
			at = strings.LastIndex(rest, sep)
		}
		if at < 0 {
			return nil, false
		}
		out[name], rest = rest[:at], rest[at+len(sep):]
	}
	for _, v := range out {
		if v == "" {
			return nil, false
		}
	}
	return out, true
}

// hostedWordAt is the row of the word at args[i] and its value, with the
// number of arguments the pair takes.
func hostedWordAt(rows []hostedWordRow, args []string, i int) (hostedWordRow, string, int, bool) {
	for _, row := range rows {
		if args[i] == row.Word && i+1 < len(args) {
			return row, args[i+1], 2, true
		}
		if value, ok := strings.CutPrefix(args[i], row.Word+"="); ok {
			return row, value, 1, true
		}
	}
	return hostedWordRow{}, "", 0, false
}

// moveHostedWords moves the hosted-model words of arguments into recipes of
// the facets: each word goes to the first facet that serves its row's
// modality and lists an EngineFact. A model goes first, then the content
// pins of models a recipe holds. A word no facet takes, that does not split,
// or that names a model a recipe holds differently stays in the arguments
// with one log line, as does a model whose content pin is no plain SHA-256,
// together with that pin. It returns the arguments left.
func moveHostedWords(rows []hostedWordRow, arguments []string, facets []*registration.ProviderFacet, report func(string)) []string {
	type word struct {
		row      hostedWordRow
		at, n    int
		values   map[string]string
		original string
	}
	var words []word
	for i := 0; i < len(arguments); i++ {
		if arguments[i] == "--" {
			break
		}
		row, value, n, ok := hostedWordAt(rows, arguments, i)
		if !ok {
			continue
		}
		values, split := row.splitValue(value)
		if !split {
			report(fmt.Sprintf("hosted model word %s %q does not split as %s; it stays on the line", row.Word, value, row.Split))
			i += n - 1
			continue
		}
		words = append(words, word{row: row, at: i, n: n, values: values, original: value})
		i += n - 1
	}
	taker := func(modality string) *registration.ProviderFacet {
		for _, f := range facets {
			if len(f.Engines) > 0 && servesModality(*f, modality) {
				return f
			}
		}
		return nil
	}
	// A content pin no recipe can hold keeps its model's words on the line
	// together, so the provider reads the pair as before.
	pinnedOnLine := map[string]bool{}
	for _, w := range words {
		if content, isContent := w.values["content"]; isContent && !packageContentDigest.MatchString(strings.ToLower(strings.TrimPrefix(content, "sha256:"))) {
			pinnedOnLine[w.values["store"]+"/"+w.values["object"]] = true
		}
	}
	moved := map[int]bool{}
	for k, w := range words {
		if _, isModel := w.values["name"]; !isModel {
			continue
		}
		if pinnedOnLine[w.values["store"]+"/"+w.values["object"]] {
			report(fmt.Sprintf("hosted model word %s %q stays on the line with its content pin", w.row.Word, w.original))
			continue
		}
		f := taker(w.row.Modality)
		if f == nil {
			report(fmt.Sprintf("hosted model word %s %q: no installed engine package takes %s models; it stays on the line", w.row.Word, w.original, w.row.Modality))
			continue
		}
		name, object := w.values["name"], registration.RecipeObject{Role: "model", Store: w.values["store"], Object: w.values["object"]}
		if at := slices.IndexFunc(f.Recipes, func(r registration.ModelRecipe) bool { return r.Model == name }); at >= 0 {
			if !slices.ContainsFunc(f.Recipes[at].Objects, func(o registration.RecipeObject) bool { return o.Store == object.Store && o.Object == object.Object }) {
				report(fmt.Sprintf("hosted model word %s %q names a model a recipe holds with another object; it stays on the line", w.row.Word, w.original))
				continue
			}
			moved[k] = true
			continue
		}
		modalities := []string{}
		for _, m := range f.Models {
			if m.Model == name && !slices.Contains(modalities, m.Modality) {
				modalities = append(modalities, m.Modality)
			}
		}
		if len(modalities) == 0 {
			modalities = []string{w.row.Modality}
			f.Models = append(slices.Clone(f.Models), registration.ScopedModel{Modality: w.row.Modality, Model: name})
		}
		f.Recipes = append(slices.Clone(f.Recipes), registration.ModelRecipe{Model: name, Engine: f.Engines[0].ID, Modalities: modalities,
			Objects: []registration.RecipeObject{object}})
		moved[k] = true
	}
	for k, w := range words {
		content, isContent := w.values["content"]
		if !isContent || moved[k] {
			continue
		}
		digest := strings.ToLower(strings.TrimPrefix(content, "sha256:"))
		placed := false
		for _, f := range facets {
			for r := range f.Recipes {
				at := slices.IndexFunc(f.Recipes[r].Objects, func(o registration.RecipeObject) bool {
					return o.Role == "model" && o.Store == w.values["store"] && o.Object == w.values["object"]
				})
				if at < 0 || !packageContentDigest.MatchString(digest) {
					continue
				}
				// The store object stays; the pin goes beside it as a
				// second model object.
				pin := registration.RecipeObject{Role: "model", Digest: "sha256:" + digest}
				f.Recipes = slices.Clone(f.Recipes)
				f.Recipes[r].Objects = slices.DeleteFunc(slices.Clone(f.Recipes[r].Objects), func(o registration.RecipeObject) bool {
					return o.Role == "model" && o.Digest != ""
				})
				f.Recipes[r].Objects = append(f.Recipes[r].Objects, pin)
				placed = true
			}
		}
		if !placed {
			report(fmt.Sprintf("hosted model word %s %q pins no recipe's object with a SHA-256; it stays on the line", w.row.Word, w.original))
			continue
		}
		moved[k] = true
	}
	left := make([]string, 0, len(arguments))
	skip := map[int]bool{}
	for k, w := range words {
		if moved[k] {
			for j := w.at; j < w.at+w.n; j++ {
				skip[j] = true
			}
		}
	}
	for i, a := range arguments {
		if !skip[i] {
			left = append(left, a)
		}
	}
	return left
}
