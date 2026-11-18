package main

import (
	"fmt"
	"sort"
	"strings"
)

// --abi-only (rulings 2026-11-24 appmodel-abi, 1): for each requested
// language, the binding files written from the definition's abi block, and
// nothing else. Each language registers its emitter from abi_<language>.go.
// The binding's scheduling is emitter template text, as the queued writer's
// is; the functions, layouts, constants and records it calls through come
// from the block.

type abiEmitter struct {
	files []abiFile
}

type abiFile struct {
	path string
	emit func(*Definition) (string, error)
}

var abiEmitters = map[string]abiEmitter{}

// abiBindingPrefix is the one library whose binding templates exist: the App
// Model core. Another abi block parses and is checked, and has no binding.
const abiBindingPrefix = "oa_appmodel_"

func validateAbiOnly(def *Definition, want []string) error {
	if def.Abi == nil {
		return fmt.Errorf("--abi-only: the definition declares no abi block")
	}
	if def.Abi.Prefix != abiBindingPrefix {
		return fmt.Errorf("--abi-only: no binding template exists for abi %s (prefix %s)", def.Abi.Name, def.Abi.Prefix)
	}
	for _, lang := range want {
		if _, ok := abiEmitters[lang]; !ok {
			return fmt.Errorf("--abi-only: the %s backend has no abi binding emitter", lang)
		}
	}
	if len(abiLanguages(want)) == 0 {
		return fmt.Errorf("--abi-only: no requested language has an abi binding emitter")
	}
	return abiBindingNeeds(def.Abi)
}

func abiLanguages(want []string) []string {
	var langs []string
	for lang := range abiEmitters {
		if len(want) == 0 || contains(want, lang) {
			langs = append(langs, lang)
		}
	}
	sort.Strings(langs)
	return langs
}

// abiBindingNeeds checks that the block declares what the binding templates
// call, with the shapes they call it with. A description that drops or
// reshapes one fails generation rather than the binding's build.
func abiBindingNeeds(a *Abi) error {
	needs := map[string]string{
		"abi_version":         "uint32_t",
		"default_bounds":      "Status buffer",
		"request_id":          "uint64_t Model",
		"pending":             "uint64_t Model",
		"create":              "Status bytes bytes bytes out:Model out:error",
		"create_p":            "Status ref:bytes ref:bytes ref:bytes out:Model out:error",
		"destroy":             "Status Model",
		"kind":                "Status Model bytes out:error",
		"command":             "Status Model bytes uint64_t out:error",
		"declaration_prefix":  "Status Model bytes bytes out:error",
		"context_open":        "Status Model bytes bytes Projection out:Context out:error",
		"commit_patch":        "Status Model Context Call Projection buffer out:error",
		"replace":             "Status Model Context Projection out:error",
		"context_close":       "Status Model Context out:error",
		"context_close_cause": "Status Model Context bytes out:error",
		"context_release":     "Status Model Context out:error",
		"next":                "Status Model out:Event buffer out:error",
		"complete":            "Status Model Call ref:Completion out:error",
		"complete_read":       "Status Model Call Projection out:error",
		"callback_fault":      "Status Model Call out:error",
		"close":               "Status Model out:error",
		"session_create":      "Status Model bytes bytes out:Session",
		"session_create_p":    "Status Model ref:bytes ref:bytes out:Session",
		"session_receive":     "Status Session uint64_t bytes out:int",
		"session_receive_p":   "Status Session uint64_t ref:bytes out:int",
		"session_accept":      "Status Session ref:Event bytes out:int out:uint64_t",
		"session_accept_p":    "Status Session ref:Event ref:bytes out:int out:uint64_t",
		"session_next":        "Status Session out:uint64_t buffer",
		"session_retire":      "Status Session",
		"session_destroy":     "Status Session",
	}
	names := make([]string, 0, len(needs))
	for n := range needs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fn := a.Func(n)
		if fn == nil {
			return fmt.Errorf("abi %s: the binding calls %s%s, which the block does not declare", a.Name, a.Prefix, n)
		}
		shape := []string{fn.Result}
		for _, p := range fn.Params {
			s := p.Type
			if p.Mode != "" {
				s = p.Mode + ":" + s
			}
			shape = append(shape, s)
		}
		if got := strings.Join(shape, " "); got != needs[n] {
			return fmt.Errorf("abi %s: the binding calls %s%s as %q, and the block declares %q", a.Name, a.Prefix, n, needs[n], got)
		}
	}
	for _, want := range []struct{ enum, member string }{
		{"Status", "ok"}, {"Status", "empty"}, {"Status", "buffer"}, {"Status", "invalid"},
		{"EventKind", "reply"}, {"EventKind", "command"}, {"EventKind", "reveal"}, {"EventKind", "undo"},
		{"EventKind", "updated"}, {"EventKind", "contexts"}, {"EventKind", "tools"}, {"EventKind", "release"},
		{"EventKind", "activate"}, {"EventKind", "proposals"}, {"EventKind", "read"},
		{"EventKind", "context_retired"}, {"EventKind", "fault"},
	} {
		found := false
		for _, en := range a.Enums {
			for _, m := range en.Members {
				found = found || en.Name == want.enum && m.Name == want.member
			}
		}
		if !found {
			return fmt.Errorf("abi %s: the binding reads %s.%s, which the block does not declare", a.Name, want.enum, want.member)
		}
	}
	for _, st := range []string{"Event", "Projection", "Completion"} {
		if a.Struct(st) == nil {
			return fmt.Errorf("abi %s: the binding fills layout %s, which the block does not declare", a.Name, st)
		}
	}
	return nil
}

// abiCamel spells a snake_case word in CamelCase.
func abiCamel(s string) string {
	var b strings.Builder
	for _, part := range strings.Split(s, "_") {
		if part == "" {
			continue
		}
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}
