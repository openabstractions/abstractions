package main

import (
	"fmt"
	"sort"
)

// One-line adoption (designs/0.9.0/logging.md L2, LOG-S17). A definition
// marks the sink an application adopts with the service annotation
// adopt = "true" and declares a crash_hook method on another service.
// --adopt emits, for each requested language, one file beside that
// language's existing facade binding: a start call that resolves the
// adopted sink and the crash service through the facade, attaches the sink
// to the language's own logger and installs the generated crash hook.
// --adopt-only emits that file and nothing else, for an output root that
// holds only the facade binding.
//
// Each language registers its emitter from adopt_<language>.go.

type adoptEmitter struct {
	// path is the file's place under the output root.
	path string
	// emit renders the file's body over the enum-lowered definition.
	emit func(*Definition) (string, error)
	// extra are further files of the same adoption, such as declarations
	// beside a module.
	extra []adoptFile
}

// adoptFile is one emitted file of an adoption.
type adoptFile struct {
	path string
	emit func(*Definition) (string, error)
}

// files are every file of the adoption, the main one first.
func (e adoptEmitter) files() []adoptFile {
	return append([]adoptFile{{e.path, e.emit}}, e.extra...)
}

var adoptEmitters = map[string]adoptEmitter{}

// adoptLanguages are the requested languages that have an adoption
// emitter, or every such language when the run names none.
func adoptLanguages(want []string) []string {
	var langs []string
	for lang := range adoptEmitters {
		if len(want) == 0 || contains(want, lang) {
			langs = append(langs, lang)
		}
	}
	sort.Strings(langs)
	return langs
}

// adoptServices finds the adopted sink and the crash_hook service.
func adoptServices(def *Definition) (sink, crash Service, report Method, err error) {
	var sinks, crashes int
	for _, svc := range def.Services {
		if svc.Adopt {
			sink = svc
			sinks++
		}
		if m, ok := crashHookMethod(svc); ok {
			crash, report = svc, m
			crashes++
		}
	}
	if sinks != 1 || crashes != 1 {
		return Service{}, Service{}, Method{}, fmt.Errorf("adoption needs exactly one adopt service and one crash_hook method; found %d and %d", sinks, crashes)
	}
	return sink, crash, report, nil
}

// adoptConstantNames are the definition's constants every adoption emitter
// takes its levels and crash timeouts from (ruling 2026-11-23 logging
// adoption M1). No emitter writes these numbers itself.
var adoptConstantNames = []string{"level_debug", "level_info", "level_warn", "level_error", "crash_level", "crash_flush_timeout_ms", "crash_report_timeout_ms"}

// adoptConstants reads those constants and no others; generation fails when
// one is absent. Another integer constant of the definition, such as
// package_format_version, is no level or crash timeout.
func adoptConstants(def *Definition) (map[string]int64, error) {
	out := map[string]int64{}
	for _, c := range def.Consts {
		if len(c.Ints) == 1 && len(c.Strings) == 0 && contains(adoptConstantNames, c.Name) {
			out[c.Name] = c.Ints[0]
		}
	}
	for _, name := range adoptConstantNames {
		if _, ok := out[name]; !ok {
			return nil, fmt.Errorf("adoption needs the integer constant %s in the definition", name)
		}
	}
	return out, nil
}

func validateAdopt(def *Definition, want []string) error {
	if _, _, _, err := adoptServices(def); err != nil {
		return err
	}
	if _, err := adoptConstants(def); err != nil {
		return err
	}
	for _, lang := range want {
		if _, ok := adoptEmitters[lang]; !ok {
			return fmt.Errorf("--adopt: the %s backend has no adoption emitter", lang)
		}
	}
	if len(adoptLanguages(want)) == 0 {
		return fmt.Errorf("--adopt: no requested language has an adoption emitter")
	}
	return nil
}
