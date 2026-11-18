package main

import (
	"fmt"
	"slices"
	"strings"
)

// jsResolvable is the definition's covered services when its JavaScript
// line asks for typed resolution (--resolve).
func jsResolvable(s *Definition) []resolved {
	if !s.Resolve || s.NoIPC || len(s.Services) == 0 {
		return nil
	}
	rs, err := resolveServices(s, "", s.SDKNames)
	if err != nil {
		fail(fmt.Errorf("typed resolution: %w", err))
	}
	if err := checkResolveNames("javascript", rs, "resolveService"); err != nil {
		fail(err)
	}
	return rs
}

// jsResolve emits each covered service's contract constant and its resolve
// function over a facade Machine (rulings 2026-11-24 generated-only-2, 1).
func jsResolve(b *strings.Builder, s *Definition) {
	for _, r := range jsResolvable(s) {
		cname, rname := contractName("javascript", r), resolverName("javascript", r)
		doc := firstSentence(r.Svc.Doc)
		if doc != "" {
			doc = " " + doc
		}
		expr, wait, wrapper := pascalCase(r.Svc.Name)+"Client(binding)", "", ""
		if row := jsClientRow(s, r); row != nil {
			// The wrapper's module is the package root, which imports this
			// one; a dynamic import keeps this module a codec that loads alone
			// (the Panel loads it as one, monitor/icon/gen/native.go).
			expr = row.expr
			wrapper = fmt.Sprintf("  const {%s} = await import(%q);\n", row.name, row.specifier)
		} else {
			if err := waitBound("javascript", r); err != nil {
				fail(err)
			}
			if r.WaitMax > 0 {
				// The call budget plus the longest wait a method takes.
				wait = fmt.Sprintf(", waitMs: %d", r.WaitMax)
			}
			expr = "new " + expr
		}
		fmt.Fprintf(b, "\n/** The contract identity %s requests. */\nexport const %s = %q;\n", rname, cname, r.Svc.WireName)
		fmt.Fprintf(b, "/** Bind %s through a facade Machine.%s */\nexport async function %s(machine, options = {}) {\n  const {guarantees = [], scope = 'any'} = options;\n  const binding = await machine.resolveService(%s, {guarantees, scope%s});\n%s  return %s;\n}\n",
			r.Svc.WireName, strings.ReplaceAll(doc, "*/", "* /"), rname, cname, wait, wrapper, expr)
	}
}

// jsRow is a JavaScript client row: the module the returned value's class
// comes from, relative to the generated internal module, the class and the
// expression over binding.
type jsRow struct{ specifier, name, expr string }

// jsClientRow reads r's JavaScript client row, specifier:Name|expression, or nil.
func jsClientRow(s *Definition, r resolved) *jsRow {
	v, ok := s.SDKNames.value(r.Svc.WireName, "javascript", "client")
	if !ok {
		return nil
	}
	spec := strings.SplitN(v, "|", 2)
	i := strings.LastIndex(spec[0], ":")
	if len(spec) != 2 || i < 1 || i == len(spec[0])-1 || spec[1] == "" {
		fail(fmt.Errorf("javascript client row of %s is specifier:Name|expression", r.Svc.WireName))
	}
	return &jsRow{spec[0][:i], spec[0][i+1:], spec[1]}
}

// jsResolveNames are the classes each client row's module supplies.
func jsResolveNames(s *Definition) map[string][]string {
	imports := map[string][]string{}
	for _, r := range jsResolvable(s) {
		if row := jsClientRow(s, r); row != nil && !slices.Contains(imports[row.specifier], row.name) {
			imports[row.specifier] = append(imports[row.specifier], row.name)
		}
	}
	return imports
}

// jsResolveSpecifiers are the modules jsResolve's client rows import.
func jsResolveSpecifiers(s *Definition) []string {
	return sortedKeys(jsResolveNames(s))
}

// jsResolveDecls are the TypeScript declarations of jsResolve's exports.
func jsResolveDecls(s *Definition, values map[string]string) {
	for _, r := range jsResolvable(s) {
		cname, rname := contractName("javascript", r), resolverName("javascript", r)
		values[cname] = fmt.Sprintf("export declare const %s: %q;\n", cname, r.Svc.WireName)
		ret := pascalCase(r.Svc.Name) + "Client"
		if jsClientRow(s, r) != nil {
			ret = "unknown"
		}
		values[rname] = fmt.Sprintf("export declare function %s(machine: { resolveService(contract: string, options?: { guarantees?: string[]; scope?: \"any\" | \"local\" | \"remote\"; waitMs?: number }): Promise<FrameTransport> }, options?: { guarantees?: string[]; scope?: \"any\" | \"local\" | \"remote\" }): Promise<%s>;\n", rname, ret)
	}
}
