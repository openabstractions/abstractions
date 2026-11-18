package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Short calls: a sequence of existing calls declared once in
// <service>.recipes.json, in Arazzo 1.1.0's JSON shape, and generated into each
// language. The format is a preview in 0.9.1. The file names its Thrift sources in sourceDescriptions; every
// step's operationId is <wire_name>.<Method> of one of their services, or a
// step names another workflow of the same file by workflowId. The constructs
// are a closed list: an Arazzo step with parameters, successCriteria,
// onSuccess, onFailure and outputs, and the extensions x-oa-submit, x-oa-wait,
// x-oa-paginate, x-oa-each, x-oa-copy, x-oa-include and x-oa-on-leave, and
// x-oa-cause on a criterion. Every object is decoded strictly, so a key outside
// that list refuses the file.
//

type recipeDoc struct {
	Arazzo             string           `json:"arazzo"`
	Info               recipeInfo       `json:"info"`
	SourceDescriptions []recipeSource   `json:"sourceDescriptions"`
	Workflows          []recipeWorkflow `json:"workflows"`
}

type recipeInfo struct {
	Title       string `json:"title"`
	Summary     string `json:"summary,omitempty"`
	Description string `json:"description,omitempty"`
	Version     string `json:"version"`
}

// recipeSource is one Thrift definition the recipes call: url is a .thrift
// file relative to the recipes file. Arazzo's type names no Thrift kind, and
// a source carries none.
type recipeSource struct {
	Name string `json:"name"`
	URL  string `json:"url"`
	Type string `json:"type"`
}

type recipeWorkflow struct {
	WorkflowID  string            `json:"workflowId"`
	Summary     string            `json:"summary,omitempty"`
	Description string            `json:"description,omitempty"`
	Inputs      *recipeSchema     `json:"inputs,omitempty"`
	Steps       []recipeStep      `json:"steps"`
	Outputs     map[string]string `json:"outputs,omitempty"`
}

// recipeSchema is the JSON Schema subset an input takes: an object of named
// properties, each a string, integer, boolean, binary string, array, or a
// Thrift record named by x-oa-type as <source>.<Type>.
type recipeSchema struct {
	Type        string                   `json:"type,omitempty"`
	Format      string                   `json:"format,omitempty"`
	Description string                   `json:"description,omitempty"`
	Items       *recipeSchema            `json:"items,omitempty"`
	Properties  map[string]*recipeSchema `json:"properties,omitempty"`
	Required    []string                 `json:"required,omitempty"`
	OAType      string                   `json:"x-oa-type,omitempty"`
	// Sink marks a binary input the short call writes to, from start to end.
	Sink bool `json:"x-oa-sink,omitempty"`
}

type recipeStep struct {
	StepID          string            `json:"stepId"`
	Description     string            `json:"description,omitempty"`
	OperationID     string            `json:"operationId,omitempty"`
	WorkflowID      string            `json:"workflowId,omitempty"`
	Parameters      []recipeParam     `json:"parameters,omitempty"`
	SuccessCriteria []recipeCriterion `json:"successCriteria,omitempty"`
	OnSuccess       []recipeAction    `json:"onSuccess,omitempty"`
	OnFailure       []recipeAction    `json:"onFailure,omitempty"`
	Outputs         map[string]string `json:"outputs,omitempty"`
	Submit          *recipeSubmit     `json:"x-oa-submit,omitempty"`
	Wait            *recipeWait       `json:"x-oa-wait,omitempty"`
	Paginate        *recipePaginate   `json:"x-oa-paginate,omitempty"`
	Each            *recipeEach       `json:"x-oa-each,omitempty"`
	Copy            *recipeCopy       `json:"x-oa-copy,omitempty"`
	Include         *recipeInclude    `json:"x-oa-include,omitempty"`
	OnLeave         *recipeLeave      `json:"x-oa-on-leave,omitempty"`
}

// recipeInclude adds values to a list member of a parameter before the call
// and holds the answer to them: each value of values missing from the list
// named by into (<parameter>#<JSON pointer>) is appended, in order, to a copy
// of the list. When the step's success criteria hold and the response holds
// kept, kept must hold every value of the list sent; otherwise the step's
// cause is "<cause>: <value>". Only a step that calls once takes it.
type recipeInclude struct {
	Values string `json:"values"`
	Into   string `json:"into"`
	Kept   string `json:"kept"`
	Cause  string `json:"cause"`
}

type recipeParam struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

// recipeCriterion is an Arazzo simple condition: <expression>, !<expression>,
// or <expression> == or != a literal ('word', a number, true or false), a
// run value of the same type, or null, which holds for an absent optional
// value (an absent parent included). Alternatives joined by " || " hold when
// any holds. Cause, when set, is the step's cause when the condition is
// false, in place of the value it read.
type recipeCriterion struct {
	Condition string `json:"condition"`
	Cause     string `json:"x-oa-cause,omitempty"`
}

// alternatives splits a condition into the alternatives " || " joins.
func alternatives(c string) []string { return strings.Split(strings.TrimSpace(c), " || ") }

// recipeAction is an Arazzo success or failure action: end, goto a step, or
// (failure only) retry the step up to retryLimit times. A retry repeats its
// own step and waits for no timer, so stepId and retryAfter are refused.
type recipeAction struct {
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	StepID     string            `json:"stepId,omitempty"`
	RetryLimit int               `json:"retryLimit,omitempty"`
	RetryAfter *json.Number      `json:"retryAfter,omitempty"`
	Criteria   []recipeCriterion `json:"criteria,omitempty"`
}

// recipeSubmit is Smithy's idempotencyToken over a keyed method: the key, the
// reconcile call and the attempt advance.
type recipeSubmit struct {
	Key       string `json:"key"`
	Reconcile string `json:"reconcile"`
	Attempt   string `json:"attempt,omitempty"`
}

// recipeWait is Smithy's waitable, served by a Follow call that returns when
// the work changes; it names no timer. The step's call repeats with the
// argument named follow set to next, starting from the step's own parameter,
// until the response meets until. The success criteria hold on every call.
//
// until is one condition or several joined by " || ", any of which ends the
// wait.
//
// yield makes the workflow a stream: after each response meets the success
// criteria, a present value of yield is given to the caller, and then until
// is tested, so the value that ends the wait is the last one given. A
// yielding workflow has this one step, no outputs, and no onSuccess,
// onFailure or x-oa-on-leave. Each language gives the values in its own
// iterator form. restart, which goes with yield, is a condition on the
// response: when it holds, the response gives nothing and the next call
// starts again from the follow argument's start.
type recipeWait struct {
	Follow  string `json:"follow"`
	Next    string `json:"next"`
	Until   string `json:"until"`
	Yield   string `json:"yield,omitempty"`
	Restart string `json:"restart,omitempty"`
}

// recipePaginate is Smithy's paginated, with its names: the step's call
// repeats with the argument named inputToken set to outputToken, over the list
// items, until an item ($x-oa-item) meets until. atEnd, when true before that,
// is the step's failure. collect keeps value of every item that meets where.
type recipePaginate struct {
	InputToken  string         `json:"inputToken"`
	OutputToken string         `json:"outputToken"`
	Items       string         `json:"items"`
	Until       string         `json:"until"`
	AtEnd       string         `json:"atEnd,omitempty"`
	Collect     *recipeCollect `json:"collect,omitempty"`
}

type recipeCollect struct {
	Where string `json:"where,omitempty"`
	Value string `json:"value"`
}

// recipeEach runs the step once per element of items, or once per cut bytes
// of a binary input, at most parallel at once (an integer input; one when
// absent). Each run sees $x-oa-item and $x-oa-offset. items may end in
// [*].<member>, the one member of each element. among keeps only the items
// whose named member holds a value of the list expression it names.
//
// cutEncoded "call" groups consecutive items into runs and calls once per
// run. A run closes when the next item would make the step's request fail to
// encode within one IPC frame, the field's declared limits included; an item
// that fails alone is a run of its own. A list output joins the runs' lists,
// an integer output sums them, and any other output is the first run's. An
// output named in perRun is the list of every run's value, in run order.
type recipeEach struct {
	Items      string            `json:"items"`
	Cut        int64             `json:"cut,omitempty"`
	Parallel   string            `json:"parallel,omitempty"`
	CutEncoded string            `json:"cutEncoded,omitempty"`
	PerRun     []string          `json:"perRun,omitempty"`
	Among      map[string]string `json:"among,omitempty"`
}

// recipeCopy reads a whole result in ranges and writes it in order to the
// sink input named by to. The step's call repeats with the argument named
// offset advanced by the value of the argument named length; the first call
// reads offset zero alone, and later calls run up to parallel at once (an
// integer input; one when absent or below one). data is each response's
// bytes, total the whole size, eof true on the last range, and pin a value
// the first response fixes and every later one repeats. A short range moves
// the later offsets: the reads in flight are dropped and reading continues
// after the bytes written. The step's outputs read $x-oa-written, the bytes
// written.
type recipeCopy struct {
	Offset   string `json:"offset"`
	Length   string `json:"length"`
	Data     string `json:"data"`
	Total    string `json:"total"`
	EOF      string `json:"eof"`
	Pin      string `json:"pin,omitempty"`
	To       string `json:"to"`
	Parallel string `json:"parallel,omitempty"`
}

// recipeStar matches an items path that ends in [*].<member>.
var recipeStar = regexp.MustCompile(`^(.+)\[\*\]\.([A-Za-z][A-Za-z0-9_]*)$`)

// splitStar splits an expression ending in [*].<member> into the list
// expression and the member.
func splitStar(e string) (string, string, bool) {
	m := recipeStar.FindStringSubmatch(e)
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// listLimit is the most elements a list field declares, or 0 for no limit.
func listLimit(f Field) int {
	spec := f.Ann["length"]
	if spec == "" {
		return 0
	}
	_, hi, err := parseBounds(spec, 32, true)
	if err != nil || hi == "" {
		return 0
	}
	n, err := strconv.Atoi(hi)
	if err != nil {
		return 0
	}
	return n
}

// recipeLeave is what a workflow does with this step's work when it ends
// before its last step succeeds: cancel calls operationId, keep leaves it.
type recipeLeave struct {
	Policy      string        `json:"policy"`
	OperationID string        `json:"operationId,omitempty"`
	Parameters  []recipeParam `json:"parameters,omitempty"`
}

// waitUntil splits an x-oa-wait until into its conditions.
func waitUntil(until string) []string { return strings.Split(until, " || ") }

var recipeIdent = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*$`)

// decodeRecipes reads one recipes file strictly.
func decodeRecipes(r io.Reader) (*recipeDoc, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var doc recipeDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("recipes: %w (the constructs are a closed list: step, x-oa-submit, x-oa-wait, x-oa-paginate, x-oa-each, x-oa-copy, x-oa-include, onFailure, x-oa-on-leave, x-oa-cause)", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("recipes: one JSON document expected")
	}
	return &doc, validateRecipes(&doc)
}

// validateRecipes checks the shape the strict decode cannot.
func validateRecipes(doc *recipeDoc) error {
	if doc.Arazzo != "1.1.0" {
		return fmt.Errorf("recipes: arazzo must be 1.1.0, not %q", doc.Arazzo)
	}
	if len(doc.SourceDescriptions) == 0 {
		return fmt.Errorf("recipes: sourceDescriptions names no Thrift definition")
	}
	sources := map[string]bool{}
	for _, s := range doc.SourceDescriptions {
		if !recipeIdent.MatchString(s.Name) || sources[s.Name] {
			return fmt.Errorf("recipes: source name %q is empty, repeated or not an identifier", s.Name)
		}
		if s.Type != "" {
			return fmt.Errorf("recipes: source %s has type %q; a Thrift source has no type, its url ends in .thrift", s.Name, s.Type)
		}
		if !strings.HasSuffix(s.URL, ".thrift") && !strings.HasSuffix(s.URL, ".recipes.json") || strings.Contains(s.URL, "://") || filepath.IsAbs(s.URL) {
			return fmt.Errorf("recipes: source %s must have a relative .thrift or .recipes.json url", s.Name)
		}
		sources[s.Name] = true
	}
	workflows := map[string]bool{}
	for _, w := range doc.Workflows {
		if !recipeIdent.MatchString(w.WorkflowID) || workflows[w.WorkflowID] {
			return fmt.Errorf("recipes: workflowId %q is empty, repeated or not an identifier", w.WorkflowID)
		}
		workflows[w.WorkflowID] = true
	}
	for _, w := range doc.Workflows {
		if len(w.Steps) == 0 {
			return fmt.Errorf("recipes: workflow %s has no steps", w.WorkflowID)
		}
		if w.Inputs != nil && w.Inputs.Type != "object" {
			return fmt.Errorf("recipes: workflow %s inputs must be an object schema", w.WorkflowID)
		}
		steps := map[string]bool{}
		for _, s := range w.Steps {
			if !recipeIdent.MatchString(s.StepID) || steps[s.StepID] {
				return fmt.Errorf("recipes: %s stepId %q is empty, repeated or not an identifier", w.WorkflowID, s.StepID)
			}
			steps[s.StepID] = true
		}
		for _, s := range w.Steps {
			where := w.WorkflowID + "." + s.StepID
			if (s.OperationID == "") == (s.WorkflowID == "") {
				return fmt.Errorf("recipes: %s names exactly one of operationId and workflowId", where)
			}
			if src, _, ok := recipeExternal(s.WorkflowID); ok {
				if !sources[src] {
					return fmt.Errorf("recipes: %s calls a workflow of %s, which is no source", where, src)
				}
			} else if s.WorkflowID != "" && !workflows[s.WorkflowID] {
				return fmt.Errorf("recipes: %s calls workflow %s, which this file does not declare", where, s.WorkflowID)
			}
			n := 0
			for _, c := range []bool{s.Submit != nil, s.Wait != nil, s.Paginate != nil, s.Each != nil, s.Copy != nil} {
				if c {
					n++
				}
			}
			if n > 1 {
				return fmt.Errorf("recipes: %s takes at most one of x-oa-submit, x-oa-wait, x-oa-paginate, x-oa-each and x-oa-copy", where)
			}
			for _, a := range s.OnSuccess {
				if a.Type != "end" && a.Type != "goto" {
					return fmt.Errorf("recipes: %s onSuccess %s has type %q; end or goto", where, a.Name, a.Type)
				}
				if a.Type == "goto" && !steps[a.StepID] {
					return fmt.Errorf("recipes: %s onSuccess %s goes to unknown step %q", where, a.Name, a.StepID)
				}
			}
			for _, a := range s.OnFailure {
				if a.RetryAfter != nil {
					return fmt.Errorf("recipes: %s onFailure %s has retryAfter; nothing waits on a timer", where, a.Name)
				}
				switch a.Type {
				case "end":
				case "retry":
					if a.RetryLimit < 1 {
						return fmt.Errorf("recipes: %s onFailure %s retry needs retryLimit of 1 or more", where, a.Name)
					}
					if a.StepID != "" {
						return fmt.Errorf("recipes: %s onFailure %s retry names step %q; a retry repeats its own step", where, a.Name, a.StepID)
					}
				case "goto":
					if !steps[a.StepID] {
						return fmt.Errorf("recipes: %s onFailure %s goes to unknown step %q", where, a.Name, a.StepID)
					}
				default:
					return fmt.Errorf("recipes: %s onFailure %s has type %q; end, goto or retry", where, a.Name, a.Type)
				}
			}
			if s.OnLeave != nil {
				switch s.OnLeave.Policy {
				case "cancel":
					if s.OnLeave.OperationID == "" {
						return fmt.Errorf("recipes: %s x-oa-on-leave cancel names the cancel operationId", where)
					}
				case "keep":
					if s.OnLeave.OperationID != "" || len(s.OnLeave.Parameters) != 0 {
						return fmt.Errorf("recipes: %s x-oa-on-leave keep calls nothing", where)
					}
				default:
					return fmt.Errorf("recipes: %s x-oa-on-leave policy is cancel or keep, not %q", where, s.OnLeave.Policy)
				}
			}
			if c := s.Copy; c != nil && (s.WorkflowID != "" || c.Offset == "" || c.Length == "" || c.Data == "" || c.Total == "" || c.EOF == "" || !strings.HasPrefix(c.To, "$inputs.")) {
				return fmt.Errorf("recipes: %s x-oa-copy repeats a call and names offset, length, data, total, eof and a sink input in to", where)
			}
			if s.Wait != nil && (s.Wait.Follow == "" || s.Wait.Next == "" || s.Wait.Until == "") {
				return fmt.Errorf("recipes: %s x-oa-wait names follow, next and until", where)
			}
			if s.Wait != nil && s.Wait.Restart != "" && s.Wait.Yield == "" {
				return fmt.Errorf("recipes: %s x-oa-wait restart goes with yield", where)
			}
			if s.Wait != nil && s.Wait.Yield != "" && (len(w.Steps) != 1 || len(w.Outputs) != 0 || len(s.Outputs) != 0 || len(s.OnSuccess) != 0 || len(s.OnFailure) != 0 || s.OnLeave != nil || s.OperationID == "") {
				return fmt.Errorf("recipes: %s x-oa-wait yield makes a stream: one step that calls an operation, with no outputs, onSuccess, onFailure or x-oa-on-leave", where)
			}
			if in := s.Include; in != nil {
				param, pointer, _ := strings.Cut(in.Into, "#")
				if n > 0 || s.OperationID == "" || !strings.HasPrefix(in.Values, "$") || !strings.HasPrefix(in.Kept, "$response.body") || !recipeIdent.MatchString(param) || !strings.HasPrefix(pointer, "/") || in.Cause == "" {
					return fmt.Errorf("recipes: %s x-oa-include goes on a step that calls once and names values, into (<parameter>#/<member>), kept ($response.body...) and cause", where)
				}
			}
			if s.Each != nil && s.Each.Cut < 0 {
				return fmt.Errorf("recipes: %s x-oa-each cut is a positive byte count", where)
			}
			if e := s.Each; e != nil {
				switch e.CutEncoded {
				case "":
					if len(e.PerRun) != 0 {
						return fmt.Errorf("recipes: %s x-oa-each perRun goes with cutEncoded call", where)
					}
				case "call":
					if e.Cut != 0 {
						return fmt.Errorf("recipes: %s x-oa-each takes cut or cutEncoded, not both", where)
					}
				default:
					return fmt.Errorf("recipes: %s x-oa-each cutEncoded is call, not %q", where, e.CutEncoded)
				}
				for _, n := range e.PerRun {
					if _, ok := s.Outputs[n]; !ok {
						return fmt.Errorf("recipes: %s x-oa-each perRun names %s, which is no output of the step", where, n)
					}
				}
				if len(e.Among) > 1 {
					return fmt.Errorf("recipes: %s x-oa-each among names one member", where)
				}
				for k, v := range e.Among {
					if !recipeIdent.MatchString(k) || !strings.HasPrefix(v, "$") {
						return fmt.Errorf("recipes: %s x-oa-each among is {\"<member>\": \"<list expression>\"}", where)
					}
				}
				if n := strings.Count(e.Items, "[*]"); n > 1 || (n == 1 && !recipeStar.MatchString(e.Items)) {
					return fmt.Errorf("recipes: %s x-oa-each items ends in one [*].<member> at most", where)
				}
			}
			if err := recipeExpressions(where, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// recipeExternal splits a workflowId of another recipes file,
// $sourceDescriptions.<source>.<workflowId>, into the source and the id.
func recipeExternal(id string) (string, string, bool) {
	rest, ok := strings.CutPrefix(id, "$sourceDescriptions.")
	if !ok {
		return "", "", false
	}
	src, flow, ok := strings.Cut(rest, ".")
	return src, flow, ok && recipeIdent.MatchString(src) && recipeIdent.MatchString(flow)
}

// recipeRetired is the expression roots the format does not take, with the
// name that replaces each.
var recipeRetired = map[string]string{"$x-oa-each.item": "$x-oa-item", "$x-oa-each.offset": "$x-oa-offset"}

// recipeExpressions refuses a retired expression root anywhere in a step.
func recipeExpressions(where string, s recipeStep) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	for old, now := range recipeRetired {
		if bytes.Contains(raw, []byte(old)) {
			return fmt.Errorf("recipes: %s reads %s; write %s", where, old, now)
		}
	}
	return nil
}

// runRecipes handles gen <file.recipes.json> <outdir|--paths> go --go-import=<source>=<package> ...
// The Go file lands in the package "recipes" beside the first source's own
// Go package.
func runRecipes(args []string, stdout io.Writer) (bool, error) {
	if len(args) == 0 || !strings.HasSuffix(args[0], ".recipes.json") {
		return false, nil
	}
	if len(args) < 2 {
		return true, fmt.Errorf("usage: gen <file.recipes.json> <outdir|--paths> go --go-import=<source>=<package> ...")
	}
	path, out := args[0], args[1]
	imports := map[string]string{}
	jsSpec := map[string]string{}
	rustSpec := map[string]string{}
	var only []string
	var langs []string
	for _, a := range args[2:] {
		switch {
		case strings.HasPrefix(a, "--rust-import="):
			k, v, ok := strings.Cut(strings.TrimPrefix(a, "--rust-import="), "=")
			if !ok || k == "" || v == "" || rustSpec[k] != "" {
				return true, fmt.Errorf("--rust-import requires one source=crate per source")
			}
			rustSpec[k] = v
		case strings.HasPrefix(a, "--workflows="):
			only = strings.Split(strings.TrimPrefix(a, "--workflows="), ",")
		case strings.HasPrefix(a, "--go-import="):
			k, v, ok := strings.Cut(strings.TrimPrefix(a, "--go-import="), "=")
			if !ok || k == "" || v == "" || imports[k] != "" {
				return true, fmt.Errorf("--go-import requires one source=package-path per source")
			}
			imports[k] = v
		case strings.HasPrefix(a, "--js-import="):
			k, v, ok := strings.Cut(strings.TrimPrefix(a, "--js-import="), "=")
			if !ok || k == "" || v == "" {
				return true, fmt.Errorf("--js-import requires one source=module per source")
			}
			jsSpec[k] = v
		case a == "go":
			langs = append(langs, a)
		case a == "javascript", a == "cpp", a == "python", a == "rust":
			langs = append(langs, a)
		default:
			return true, fmt.Errorf("%s: %s is not taken; short calls are generated for go, javascript, cpp, python and rust", path, a)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return true, err
	}
	doc, err := decodeRecipes(bytes.NewReader(raw))
	if err != nil {
		return true, fmt.Errorf("%s: %w", path, err)
	}
	if err := keepWorkflows(doc, only); err != nil {
		return true, fmt.Errorf("%s: %w", path, err)
	}
	sources := map[string]*recipeSrc{}
	jsImports := map[string]string{}
	jsOut := ""
	goOut := ""
	for _, s := range doc.SourceDescriptions {
		if strings.HasSuffix(s.URL, ".recipes.json") {
			continue
		}
		def, err := loadDefinition(filepath.Join(filepath.Dir(path), filepath.FromSlash(s.URL)))
		if err != nil {
			return true, fmt.Errorf("%s: source %s: %w", path, s.Name, err)
		}
		if jsNs := namespaceFor(def.Namespaces, "javascript"); jsNs != "" {
			parts := strings.Split(jsNs, ".")
			jsImports[s.Name] = "../" + parts[len(parts)-1] + "/index.mjs"
			if jsOut == "" {
				parts[len(parts)-1] = "recipes"
				jsOut = "js/" + strings.Join(parts, "/")
			}
		}
		if goOut == "" {
			ns := namespaceFor(def.Namespaces, "go")
			if ns == "" {
				return true, fmt.Errorf("%s: source %s declares no Go namespace", path, s.Name)
			}
			parts := strings.Split(ns, ".")
			parts[len(parts)-1] = "recipes"
			goOut = "go/" + strings.Join(parts, "/")
		}
		sources[s.Name] = &recipeSrc{name: s.Name, def: enumCarriers(def), imp: imports[s.Name]}
	}
	for _, s := range doc.SourceDescriptions {
		if !strings.HasSuffix(s.URL, ".recipes.json") {
			continue
		}
		ext, err := loadRecipeSource(filepath.Join(filepath.Dir(path), filepath.FromSlash(s.URL)), imports)
		if err != nil {
			return true, fmt.Errorf("%s: source %s: %w", path, s.Name, err)
		}
		ext.name, ext.imp, ext.js = s.Name, imports[s.Name], jsSpec[s.Name]
		jsImports[s.Name] = ext.js
		sources[s.Name] = ext
	}
	// A source of another recipes file, whose clients a step of this file
	// constructs, takes its module from --js-import as Go takes --go-import.
	for k, v := range jsSpec {
		if _, ok := jsImports[k]; !ok {
			jsImports[k] = v
		}
	}
	if len(langs) == 1 && langs[0] == "javascript" {
		return true, writeRecipesJS(doc, sources, jsImports, path, out, jsOut, stdout)
	}
	if len(langs) == 1 && langs[0] == "cpp" {
		return true, writeRecipesCpp(doc, sources, path, out, stdout)
	}
	if len(langs) == 1 && langs[0] == "python" {
		return true, writeRecipesPython(doc, sources, path, out, stdout)
	}
	if len(langs) == 1 && langs[0] == "rust" {
		return true, writeRecipesRust(doc, sources, rustSpec, path, out, stdout)
	}
	file := goOut + "/" + strings.TrimSuffix(filepath.Base(path), ".recipes.json") + "_recipes.go"
	if out == "--paths" {
		_, err := fmt.Fprintln(stdout, file)
		return true, err
	}
	for name, s := range sources {
		if s.imp == "" && (s.def != nil || usesExternal(doc, name)) {
			return true, fmt.Errorf("%s: source %s has no --go-import", path, name)
		}
	}
	body, err := emitRecipesGo(doc, sources, "recipes")
	if err != nil {
		return true, fmt.Errorf("%s: %w", path, err)
	}
	formatted, err := format.Source([]byte(body))
	if err != nil {
		return true, fmt.Errorf("%s: the generated Go does not parse: %w", path, err)
	}
	text := banner("go", path, string(formatted))
	target := filepath.Join(out, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return true, err
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		return true, err
	}
	_, err = fmt.Fprintf(stdout, "%-12s %-16s %5d lines  %s\n", "go", file, strings.Count(text, "\n"), "short calls")
	return true, err
}

// keepWorkflows narrows doc to the workflows only names, in the file's
// order; no names keeps every workflow. A kept workflow that calls one left
// out refuses the file.
func keepWorkflows(doc *recipeDoc, only []string) error {
	if len(only) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, n := range only {
		want[n] = true
	}
	var kept []recipeWorkflow
	for _, w := range doc.Workflows {
		if want[w.WorkflowID] {
			kept = append(kept, w)
			delete(want, w.WorkflowID)
		}
	}
	for n := range want {
		return fmt.Errorf("--workflows names %s, which the file does not declare", n)
	}
	for _, w := range kept {
		for _, s := range w.Steps {
			if s.WorkflowID != "" && !slices.ContainsFunc(kept, func(k recipeWorkflow) bool { return k.WorkflowID == s.WorkflowID }) {
				return fmt.Errorf("workflow %s calls %s, which --workflows leaves out", w.WorkflowID, s.WorkflowID)
			}
		}
	}
	doc.Workflows = kept
	return nil
}

// usesExternal reports whether a step of doc calls a workflow of source.
func usesExternal(doc *recipeDoc, source string) bool {
	for _, w := range doc.Workflows {
		for _, s := range w.Steps {
			if src, _, ok := recipeExternal(s.WorkflowID); ok && src == source {
				return true
			}
		}
	}
	return false
}

// recipeSrc is one loaded source definition and its Go package. A source
// that is another recipes file has no def; recipes holds that file and its
// own sources, and js the module its JavaScript is imported from.
type recipeSrc struct {
	name    string
	def     *Definition
	imp     string
	recipes *recipeDoc
	srcs    map[string]*recipeSrc
	js      string
}

// loadRecipeSource reads another recipes file and its Thrift sources, each
// with the Go package imports names for it.
func loadRecipeSource(path string, imports map[string]string) (*recipeSrc, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	doc, err := decodeRecipes(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	srcs := map[string]*recipeSrc{}
	for _, s := range doc.SourceDescriptions {
		if !strings.HasSuffix(s.URL, ".thrift") {
			return nil, fmt.Errorf("source %s: a called recipes file names Thrift sources only", s.Name)
		}
		def, err := loadDefinition(filepath.Join(filepath.Dir(path), filepath.FromSlash(s.URL)))
		if err != nil {
			return nil, fmt.Errorf("source %s: %w", s.Name, err)
		}
		srcs[s.Name] = &recipeSrc{name: s.Name, def: enumCarriers(def), imp: imports[s.Name]}
	}
	return &recipeSrc{recipes: doc, srcs: srcs}, nil
}

// recipeOp is one resolved operationId.
type recipeOp struct {
	src *recipeSrc
	svc Service
	m   Method
}

func resolveRecipeOp(sources map[string]*recipeSrc, id string) (recipeOp, error) {
	dot := strings.LastIndex(id, ".")
	if dot < 0 {
		return recipeOp{}, fmt.Errorf("operationId %q is not <wire_name>.<Method>", id)
	}
	wire, method := id[:dot], id[dot+1:]
	names := make([]string, 0, len(sources))
	for n := range sources {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if sources[n].def == nil {
			continue
		}
		for _, svc := range sources[n].def.Services {
			if svc.WireName != wire {
				continue
			}
			for _, m := range svc.Methods {
				if m.Name == method {
					return recipeOp{src: sources[n], svc: svc, m: m}, nil
				}
			}
			return recipeOp{}, fmt.Errorf("operationId %s: service %s has no method %s", id, wire, method)
		}
	}
	return recipeOp{}, fmt.Errorf("operationId %s: no source declares service %s", id, wire)
}

// writeRecipesJS writes the JavaScript module of a recipes file beside the
// first source's generated JavaScript client.
func writeRecipesJS(doc *recipeDoc, sources map[string]*recipeSrc, imports map[string]string, path, out, dir string, stdout io.Writer) error {
	if dir == "" {
		return fmt.Errorf("%s: the first source declares no JavaScript namespace", path)
	}
	file := dir + "/" + strings.TrimSuffix(filepath.Base(path), ".recipes.json") + "_recipes.mjs"
	if out == "--paths" {
		_, err := fmt.Fprintln(stdout, file)
		return err
	}
	body, err := emitRecipesJS(doc, sources, imports)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	text := banner("javascript", path, body)
	target := filepath.Join(out, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%-12s %-16s %5d lines  %s\n", "javascript", file, strings.Count(text, "\n"), "short calls")
	return err
}

// writeRecipesCpp writes the C++ header of a recipes file beside the first
// source's generated C++ records.
func writeRecipesCpp(doc *recipeDoc, sources map[string]*recipeSrc, path, out string, stdout io.Writer) error {
	ns := cppRecipesNamespace(doc, sources)
	if ns == "" {
		return fmt.Errorf("%s: the first source declares no C++ namespace", path)
	}
	file := "cpp/" + strings.ReplaceAll(ns, ".", "/") + "/" + strings.TrimSuffix(filepath.Base(path), ".recipes.json") + "_recipes.h"
	if out == "--paths" {
		_, err := fmt.Fprintln(stdout, file)
		return err
	}
	body, err := emitRecipesCpp(doc, sources)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	text := banner("cpp", path, body)
	target := filepath.Join(out, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(target, []byte(text), 0o644); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%-12s %-16s %5d lines  %s\n", "cpp", file, strings.Count(text, "\n"), "short calls")
	return err
}
