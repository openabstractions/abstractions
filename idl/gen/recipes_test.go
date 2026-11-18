package main

import (
	"bytes"
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const recipeBase = `{"arazzo": "1.1.0", "info": {"title": "t", "version": "1"},
 "sourceDescriptions": [{"name": "s", "url": "s.thrift"SOURCE}],
 "workflows": [{"workflowId": "W", "steps": [STEP]}]}`

func TestRecipeConstructsClosed(t *testing.T) {
	file := func(step, source string) string {
		return strings.Replace(strings.Replace(recipeBase, "STEP", step, 1), "SOURCE", source, 1)
	}
	ok := `{"stepId": "a", "operationId": "x/y@1.M", "onFailure": [{"name": "f", "type": "end"}, {"name": "r", "type": "retry", "retryLimit": 1, "criteria": [{"condition": "$response.body#/reason == 'content:unknown'"}]}], "x-oa-on-leave": {"policy": "keep"}}`
	if _, err := decodeRecipes(strings.NewReader(file(ok, ""))); err != nil {
		t.Fatalf("a step of listed constructs is refused: %v", err)
	}
	if _, err := decodeRecipes(strings.NewReader(file(ok, `, "type": "x-oa-thrift"`))); err == nil {
		t.Error("a source of type x-oa-thrift: accepted")
	}
	for name, step := range map[string]string{
		"unlisted extension":  `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-sleep": {"ms": 5}}`,
		"unlisted step key":   `{"stepId": "a", "operationId": "x/y@1.M", "requestBody": {}}`,
		"two repeat kinds":    `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l"}, "x-oa-paginate": {"inputToken": "c", "outputToken": "n", "items": "i", "until": "u"}}`,
		"retired item name":   `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l"}, "parameters": [{"name": "p", "value": "$x-oa-each.item"}]}`,
		"old paginate names":  `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-paginate": {"cursor": "c", "next": "n", "items": "i", "until": "u"}}`,
		"paginate wait":       `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-paginate": {"inputToken": "c", "outputToken": "n", "items": "i", "until": "u", "wait": "wait_ms"}}`,
		"regex criterion":     `{"stepId": "a", "operationId": "x/y@1.M", "successCriteria": [{"context": "$response.body", "condition": "^a", "type": "regex"}]}`,
		"retry after":         `{"stepId": "a", "operationId": "x/y@1.M", "onFailure": [{"name": "f", "type": "retry", "retryLimit": 1, "retryAfter": 2}]}`,
		"leave policy":        `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-on-leave": {"policy": "abandon"}}`,
		"failure action type": `{"stepId": "a", "operationId": "x/y@1.M", "onFailure": [{"name": "f", "type": "sleep"}]}`,
		"retry needs a limit": `{"stepId": "a", "operationId": "x/y@1.M", "onFailure": [{"name": "f", "type": "retry"}]}`,
		"operation or flow":   `{"stepId": "a"}`,
		"unknown goto":        `{"stepId": "a", "operationId": "x/y@1.M", "onSuccess": [{"name": "g", "type": "goto", "stepId": "zz"}]}`,
		"cut kind":            `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "cutEncoded": "size"}}`,
		"cut beside cut":      `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "cut": 5, "cutEncoded": "call"}}`,
		"cut by run":          `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "cutEncoded": "run"}}`,
		"into":                `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "cutEncoded": "call", "into": {"lists": "a", "rest": "b"}}}`,
		"alone":               `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "cutEncoded": "call", "alone": true}}`,
		"perRun without cut":  `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "perRun": ["o"]}, "outputs": {"o": "$response.body"}}`,
		"perRun of no output": `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "cutEncoded": "call", "perRun": ["o"]}}`,
		"star inside a path":  `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l[*].p.q"}}`,
		"among of two":        `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l", "among": {"a": "$inputs.x", "b": "$inputs.y"}}}`,
		"yield with outputs":  `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-wait": {"follow": "c", "next": "n", "until": "u", "yield": "$response.body"}, "outputs": {"o": "$response.body"}}`,
		"yield with retry":    `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-wait": {"follow": "c", "next": "n", "until": "u", "yield": "$response.body"}, "onFailure": [{"name": "f", "type": "retry", "retryLimit": 1}]}`,
		"include in a repeat": `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-each": {"items": "$inputs.l"}, "x-oa-include": {"values": "$inputs.v", "into": "p#/l", "kept": "$response.body#/k", "cause": "c"}}`,
		"include no cause":    `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-include": {"values": "$inputs.v", "into": "p#/l", "kept": "$response.body#/k"}}`,
		"include into no ptr": `{"stepId": "a", "operationId": "x/y@1.M", "x-oa-include": {"values": "$inputs.v", "into": "p", "kept": "$response.body#/k", "cause": "c"}}`,
	} {
		if _, err := decodeRecipes(strings.NewReader(file(step, ""))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestRecipesGenerateInferenceCalls generates the inference short calls from
// their committed recipes file and checks the result is the committed file.
func TestRecipesGenerateInferenceCalls(t *testing.T) {
	root := filepath.Join("..", "..", "openabstractions-flat", "abstraction-inference")
	out := t.TempDir()
	var report strings.Builder
	handled, err := runRecipes([]string{privateInput(t, "..", "..", "openabstractions-flat", "abstraction-inference", "inference.recipes.json"), out, "go",
		"--go-import=inference=github.com/openabstractions/abstraction-inference/go/abstraction/inference/api",
		"--go-import=contentRecipes=github.com/openabstractions/abstraction-storage/go/abstraction/storage/recipes",
		"--go-import=content=github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"}, &report)
	if !handled || err != nil {
		t.Fatalf("generate: %v", err)
	}
	rel := filepath.Join("go", "abstraction", "inference", "recipes", "inference_recipes.go")
	got, err := os.ReadFile(filepath.Join(out, rel))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join(root, rel))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("%s differs from its recipes file; regenerate it", rel)
	}
	for _, name := range []string{"func Answer(", "func Picture(", "func EmbedAll(", "func StartStored(", "contentRecipes.StoreLacking(ctx, contentReader, contentWriter, ", "type StepError struct"} {
		if !strings.Contains(string(got), name) {
			t.Errorf("generated file lacks %s", name)
		}
	}
}

// TestRecipeStepCallsWorkflow generates a workflow whose step calls another
// workflow of the file, checks the Go parses and calls it, and checks that a
// retry naming a step is refused.
func TestRecipeStepCallsWorkflow(t *testing.T) {
	root := privateInput(t, "..", "..", "openabstractions-flat", "abstraction-storage")
	raw, err := os.ReadFile(filepath.Join(root, "content.recipes.json"))
	if err != nil {
		t.Fatal(err)
	}
	outer := `{"workflowId": "Outer", "summary": "stores and commits again.",
	 "inputs": {"type": "object", "properties": {"request": {"type": "string"}, "digest": {"type": "string"}, "size": {"type": "integer"}, "data": {"type": "string", "format": "binary"}}},
	 "steps": [
	  {"stepId": "store", "workflowId": "Store", "parameters": [{"name": "request", "value": "$inputs.request"}, {"name": "digest", "value": "$inputs.digest"}, {"name": "size", "value": "$inputs.size"}, {"name": "data", "value": "$inputs.data"}],
	   "outputs": {"begun": "$outputs.begun"}},
	  {"stepId": "begin", "operationId": "abstraction.storage/content-writer@1.Begin",
	   "parameters": [{"name": "request", "value": "$inputs.request"}, {"name": "digest", "value": "$inputs.digest"}, {"name": "size", "value": "$inputs.size"}],
	   "successCriteria": [{"condition": "$response.body#/outcome == 'present'"}],
	   "onFailure": [{"name": "again", "type": "retry", "retryLimit": 1}]}
	 ],
	 "outputs": {"begun": "$steps.store.outputs.begun"}}`
	at := bytes.LastIndex(raw, []byte("]"))
	at = bytes.LastIndex(raw[:at], []byte("}")) + 1
	text := string(raw[:at]) + ",\n" + outer + string(raw[at:])
	doc, err := decodeRecipes(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	def, err := loadDefinition(filepath.Join(root, "content.thrift"))
	if err != nil {
		t.Fatal(err)
	}
	srcs := map[string]*recipeSrc{"content": {name: "content", def: enumCarriers(def), imp: "example.com/content"}}
	body, err := emitRecipesGo(doc, srcs, "recipes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := format.Source([]byte(body)); err != nil {
		t.Fatalf("generated Go does not parse: %v", err)
	}
	for _, want := range []string{"func Outer(", "Store(ctx, "} {
		if !strings.Contains(body, want) {
			t.Errorf("generated Go lacks %q", want)
		}
	}
	named := strings.Replace(text, `"type": "retry", "retryLimit": 1`, `"type": "retry", "stepId": "store", "retryLimit": 1`, 1)
	if _, err := decodeRecipes(strings.NewReader(named)); err == nil || !strings.Contains(err.Error(), "repeats its own step") {
		t.Errorf("a retry naming a step: %v", err)
	}
	js, err := emitRecipesJS(doc, srcs, map[string]string{"content": "../content/index.mjs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export function Outer(", `flow: () => ["Store", StoreFlow]`} {
		if !strings.Contains(js, want) {
			t.Errorf("generated JavaScript lacks %q", want)
		}
	}
}

// TestRecipeCutClosesAtDeclaredLength generates a step that asks Missing for
// the digest member of an array of objects, cut into calls, and checks each
// run closes at the 256 digests Missing declares, the join and perRun
// outputs, and that the Go parses.
func TestRecipeCutClosesAtDeclaredLength(t *testing.T) {
	root := privateInput(t, "..", "..", "openabstractions-flat", "abstraction-storage")
	text := `{"arazzo": "1.1.0", "info": {"title": "t", "version": "1"},
	 "sourceDescriptions": [{"name": "content", "url": "content.thrift"}],
	 "workflows": [{"workflowId": "Lacking",
	  "inputs": {"type": "object", "properties": {"objects": {"type": "array", "items": {"type": "object", "properties": {"digest": {"type": "string"}, "size": {"type": "integer"}, "data": {"type": "string", "format": "binary"}}}}}},
	  "steps": [{"stepId": "lacking", "operationId": "abstraction.storage/content-reader@1.Missing",
	   "parameters": [{"name": "digests", "value": "$x-oa-item"}],
	   "x-oa-each": {"items": "$inputs.objects[*].digest", "cutEncoded": "call", "perRun": ["outcomes"]},
	   "successCriteria": [{"condition": "$response.body#/outcome == 'answered'"}],
	   "outputs": {"missing": "$response.body#/missing", "outcomes": "$response.body#/outcome"}}],
	  "outputs": {"missing": "$steps.lacking.outputs.missing", "outcomes": "$steps.lacking.outputs.outcomes"}}]}`
	doc, err := decodeRecipes(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	def, err := loadDefinition(filepath.Join(root, "content.thrift"))
	if err != nil {
		t.Fatal(err)
	}
	srcs := map[string]*recipeSrc{"content": {name: "content", def: enumCarriers(def), imp: "example.com/content"}}
	body, err := emitRecipesGo(doc, srcs, "recipes")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := format.Source([]byte(body)); err != nil {
		t.Fatalf("generated Go does not parse: %v\n%s", err, body)
	}
	for _, want := range []string{"len(run) <= 256", "type LackingObjectsItem struct", "Data io.Reader", "lackingMissing = append(lackingMissing, response.Missing...)", "lackingOutcomes = append(lackingOutcomes, response.Outcome)", "Outcomes []content.MissingOutcome"} {
		if !strings.Contains(body, want) {
			t.Errorf("generated Go lacks %q", want)
		}
	}
	js, err := emitRecipesJS(doc, srcs, map[string]string{"content": "../content/index.mjs"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"limit: 256", `"outcomes": "each"`, `.map((x) => x?.["digest"])`} {
		if !strings.Contains(js, want) {
			t.Errorf("generated JavaScript lacks %q", want)
		}
	}
}
