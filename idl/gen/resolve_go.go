package main

import (
	"fmt"
	"go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// goResolvePath is the Go aggregate, beside the facade's Machine.
const goResolvePath = "go/client/resolve.go"

// goFacadeClient is the package goResolvePath belongs to.
const goFacadeClient = "github.com/openabstractions/abstraction-facade/go/client"

// goClientCall is how a Go client row's constructor is called.
type goClientCall struct {
	importPath, fn, result string
	binding, err           bool
}

// readGoClientCall finds the constructor a Go client row names and reads its
// shape: (listen.FrameClient) or, inside the facade's client package,
// (Binding, Requirements); returning *T or (*T, error).
func readGoClientCall(root, value string) (goClientCall, error) {
	i := strings.LastIndex(value, ".")
	if i < 1 || !strings.HasPrefix(value, "github.com/openabstractions/") {
		return goClientCall{}, fmt.Errorf("a Go client row names import-path.Constructor, not %q", value)
	}
	call := goClientCall{importPath: value[:i], fn: value[i+1:]}
	dir := filepath.Join(root, "openabstractions-flat", filepath.FromSlash(strings.TrimPrefix(call.importPath, "github.com/openabstractions/")))
	set := gotoken.NewFileSet()
	pkgs, err := goparser.ParseDir(set, dir, func(f os.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		return goClientCall{}, fmt.Errorf("client row %s: %w", value, err)
	}
	var found *ast.FuncDecl
	for _, p := range pkgs {
		for _, f := range p.Files {
			for _, d := range f.Decls {
				if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == call.fn {
					found = fn
				}
			}
		}
	}
	if found == nil {
		return goClientCall{}, fmt.Errorf("client row %s: no function %s in %s", value, call.fn, call.importPath)
	}
	var params []string
	for _, p := range found.Type.Params.List {
		n := len(p.Names)
		if n == 0 {
			n = 1
		}
		for j := 0; j < n; j++ {
			params = append(params, goTypeText(p.Type))
		}
	}
	switch strings.Join(params, ",") {
	case "listen.FrameClient":
	case "Binding,Requirements":
		if call.importPath != goFacadeClient {
			return goClientCall{}, fmt.Errorf("client row %s: only the facade's client package takes (Binding, Requirements)", value)
		}
		call.binding = true
	default:
		return goClientCall{}, fmt.Errorf("client row %s: the constructor takes (listen.FrameClient) or (Binding, Requirements), not (%s)", value, strings.Join(params, ", "))
	}
	var results []ast.Expr
	if found.Type.Results != nil {
		for _, r := range found.Type.Results.List {
			results = append(results, r.Type)
		}
	}
	if len(results) == 2 && goTypeText(results[1]) == "error" {
		call.err = true
		results = results[:1]
	}
	if len(results) != 1 {
		return goClientCall{}, fmt.Errorf("client row %s: the constructor returns *T or (*T, error)", value)
	}
	star, ok := results[0].(*ast.StarExpr)
	var ident *ast.Ident
	if ok {
		ident, ok = star.X.(*ast.Ident)
	}
	if !ok {
		return goClientCall{}, fmt.Errorf("client row %s: the constructor returns a pointer to a type of its own package", value)
	}
	call.result = ident.Name
	return call, nil
}

func goTypeText(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return goTypeText(t.X) + "." + t.Sel.Name
	case *ast.StarExpr:
		return "*" + goTypeText(t.X)
	}
	return fmt.Sprintf("%T", e)
}

// goWireImport is the generated Go package of a definition.
func goWireImport(root string, r resolved) (string, error) {
	pkg, err := flatPackage(root, r.Path)
	if err != nil {
		return "", err
	}
	ns := namespaceFor(r.Def.Namespaces, "go")
	if ns == "" {
		return "", fmt.Errorf("%s declares no namespace", r.Path)
	}
	return "github.com/openabstractions/" + pkg + "/go/" + strings.ReplaceAll(ns, ".", "/"), nil
}

func goImportAlias(path string) string {
	rest := strings.TrimPrefix(path, "github.com/openabstractions/abstraction-")
	parts := strings.Split(rest, "/")
	if len(parts) >= 3 && parts[1] == "go" && parts[2] == "client" {
		return strings.ReplaceAll(parts[0], "-", "") + "client"
	}
	var b strings.Builder
	for _, p := range parts[2:] {
		if p == "abstraction" {
			continue
		}
		b.WriteString(strings.ReplaceAll(p, "-", ""))
	}
	return b.String() + "wire"
}

// genGoResolve emits go/client/resolve.go: every covered service's contract
// constant and its resolver on the facade's Machine.
func genGoResolve(root string, rs []resolved, names *sdkNames) (string, error) {
	if err := checkResolveNames("go", rs, "ResolveService", "ResolveServiceOnMachine"); err != nil {
		return "", err
	}
	imports := map[string]string{"context": ""}
	var consts, methods strings.Builder
	for _, r := range rs {
		cname, rname := contractName("go", r), resolverName("go", r)
		fmt.Fprintf(&consts, "\t%s = %q\n", cname, r.Svc.WireName)
		doc := firstSentence(r.Svc.Doc)
		if doc != "" {
			doc = " " + doc
		}
		if v, ok := names.value(r.Svc.WireName, "go", "client"); ok {
			call, err := readGoClientCall(root, v)
			if err != nil {
				return "", err
			}
			qual := ""
			if call.importPath != goFacadeClient {
				alias := goImportAlias(call.importPath)
				imports[call.importPath] = alias
				qual = alias + "."
			}
			fmt.Fprintf(&methods, "\n// %s binds %s.%s\nfunc (m *Machine) %s(ctx context.Context, need Requirements) (*%s%s, error) {\n", rname, r.Svc.WireName, doc, rname, qual, call.result)
			if call.binding {
				fmt.Fprintf(&methods, "\tbinding, err := m.ResolveService(ctx, %s, need)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n", cname)
				fmt.Fprintf(&methods, "\treturn %s%s(binding, need)\n}\n", qual, call.fn)
				continue
			}
			fmt.Fprintf(&methods, "\ttransport, err := m.resolve(ctx, %q, %s, need)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n", r.Capability, cname)
			if call.err {
				fmt.Fprintf(&methods, "\treturn %s%s(transport)\n}\n", qual, call.fn)
			} else {
				fmt.Fprintf(&methods, "\treturn %s%s(transport), nil\n}\n", qual, call.fn)
			}
			continue
		}
		if len(r.Unbounded) > 0 {
			return "", fmt.Errorf("%s %s: wait_ms declares no range, and a resolver returning the generated client binds the call budget plus the largest bound; declare a range or add the published bound to resolveWaitBounds", r.Svc.WireName, strings.Join(r.Unbounded, ", "))
		}
		path, err := goWireImport(root, r)
		if err != nil {
			return "", err
		}
		alias := goImportAlias(path)
		imports[path] = alias
		fmt.Fprintf(&methods, "\n// %s binds %s.%s\nfunc (m *Machine) %s(ctx context.Context, need Requirements) (*%s.%sClient, error) {\n", rname, r.Svc.WireName, doc, rname, alias, r.Svc.Name)
		fmt.Fprintf(&methods, "\ttransport, err := m.resolve(ctx, %q, %s, need)\n\tif err != nil {\n\t\treturn nil, err\n\t}\n", r.Capability, cname)
		if r.WaitMax > 0 {
			imports["time"] = ""
			imports["github.com/openabstractions/abstraction-identity/listen"] = ""
			fmt.Fprintf(&methods, "\t// A caller's time limit gains the longest wait a method of %s takes;\n\t// a call without one stays without one (IPC-D1).\n\ttransport = transport.WithDefaults(0, listen.DefaultMaxFrame).WithWait(%d * time.Millisecond)\n", r.Svc.WireName, r.WaitMax)
		}
		fmt.Fprintf(&methods, "\treturn %s.New%sClient(transport), nil\n}\n", alias, r.Svc.Name)
		for _, method := range r.Svc.Methods {
			if p, ok := goParkOf(method); !ok || p.presence == "" {
				continue
			}
			var qualifyErr error
			qualify := func(include string) string {
				for _, imp := range r.Def.Imports {
					if imp.Alias != include {
						continue
					}
					path, err := goWireImport(root, resolved{Def: imp.Def, Path: filepath.Join(filepath.Dir(r.Path), filepath.FromSlash(imp.Path))})
					if err != nil {
						qualifyErr = err
						return include
					}
					a := goImportAlias(path)
					imports[path] = a
					return a
				}
				qualifyErr = fmt.Errorf("%s %s: no include %s", r.Svc.WireName, method.Name, include)
				return include
			}
			imports["errors"] = ""
			imports["time"] = ""
			imports["github.com/openabstractions/abstraction-identity/listen"] = ""
			methods.WriteString(goParkedPresence(r.Def, r.Svc, method, cname, alias, qualify))
			if qualifyErr != nil {
				return "", qualifyErr
			}
		}
	}
	var b strings.Builder
	b.WriteString("package client\n\nimport (\n")
	paths := sortedKeys(imports)
	sort.SliceStable(paths, func(i, j int) bool {
		si, sj := !strings.Contains(paths[i], "."), !strings.Contains(paths[j], ".")
		if si != sj {
			return si
		}
		return paths[i] < paths[j]
	})
	for _, p := range paths {
		if a := imports[p]; a != "" {
			fmt.Fprintf(&b, "\t%s %q\n", a, p)
		} else {
			fmt.Fprintf(&b, "\t%q\n", p)
		}
	}
	b.WriteString(")\n\n// Contract identities: the exact versioned service each typed resolver below\n// requests. Applications can name them in status observations and ResolveService.\nconst (\n")
	b.WriteString(consts.String())
	b.WriteString(")\n")
	b.WriteString(goRestoreBinding)
	b.WriteString(methods.String())
	return b.String(), nil
}

// goRestoreBinding is the Machine's one restore call: a binding saved before
// a restart is bound again through the shared runtime's restore, which holds
// the trust rules, so the generated side adds none.
const goRestoreBinding = `
// RestoreBinding binds a reference saved for contract again without asking
// the resolver, as Binding.Reference returned it before a restart. A
// reference that names another service is refused. The reference is
// authenticated as resolution would authenticate it: the Machine's
// installation expectation or its WithProviderTrust policy.
func (m *Machine) RestoreBinding(ctx context.Context, contract string, saved ServiceReference) (Binding, error) {
	return m.core().RestoreBinding(ctx, contract, saved)
}
`
