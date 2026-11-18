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
	"sync"
)

// The context form a Go client row declares (rulings 2026-11-24
// generated-only-3, 2): where the hand type its constructor returns takes the
// caller's context. first is a method whose first argument is a
// context.Context; suffix is a <Method>Context method beside a context-free
// one. Each G-E stage generates the row's type with that form over the
// generated client and its WithContext; until then the column is checked and
// emits nothing.
var sdkContextForms = map[string]bool{"first": true, "suffix": true, "first,suffix": true}

var clientPackages sync.Map // directory -> *contextPackage

type contextPackage struct {
	results map[string]string   // function name -> the named type it returns
	forms   map[string][]string // type name -> the context form of each exported method
	err     error
}

// checkClientContext compares a Go client row's declared context form with the
// methods of the type its constructor returns. A row whose package is not under
// root's openabstractions-flat (a table outside the repository) is not checked.
func checkClientContext(root string, row sdkNameRow) error {
	i := strings.LastIndex(row.Value, ".")
	if i < 1 || !strings.HasPrefix(row.Value, "github.com/openabstractions/") {
		return fmt.Errorf("a Go client row names import-path.Constructor, not %q", row.Value)
	}
	dir := filepath.Join(root, "openabstractions-flat", filepath.FromSlash(strings.TrimPrefix(row.Value[:i], "github.com/openabstractions/")))
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	pkg := loadContextPackage(dir)
	if pkg.err != nil {
		return pkg.err
	}
	ctor := row.Value[i+1:]
	typ, ok := pkg.results[ctor]
	if !ok {
		return fmt.Errorf("%s declares no function %s returning a named type", dir, ctor)
	}
	seen := map[string]bool{}
	for _, f := range pkg.forms[typ] {
		if f != "" {
			seen[f] = true
		}
	}
	var have []string
	for f := range seen {
		have = append(have, f)
	}
	sort.Strings(have)
	want := strings.Join(have, ",")
	if want != row.Context {
		if want == "" {
			return fmt.Errorf("%s returns %s, whose calls take no context, and the row declares context form %q", ctor, typ, row.Context)
		}
		return fmt.Errorf("%s returns %s, whose calls take the context form %q, and the row declares %q", ctor, typ, want, row.Context)
	}
	return nil
}

func loadContextPackage(dir string) *contextPackage {
	if v, ok := clientPackages.Load(dir); ok {
		return v.(*contextPackage)
	}
	pkg := &contextPackage{results: map[string]string{}, forms: map[string][]string{}}
	entries, err := os.ReadDir(dir)
	if err != nil {
		pkg.err = err
	}
	fs := gotoken.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := goparser.ParseFile(fs, filepath.Join(dir, name), nil, goparser.SkipObjectResolution)
		if err != nil {
			pkg.err = err
			break
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if fd.Recv == nil {
				if fd.Type.Results != nil && len(fd.Type.Results.List) > 0 {
					if t := namedType(fd.Type.Results.List[0].Type); t != "" {
						pkg.results[fd.Name.Name] = t
					}
				}
				continue
			}
			if !fd.Name.IsExported() || fd.Name.Name == "WithContext" {
				continue
			}
			recv := namedType(fd.Recv.List[0].Type)
			form := ""
			if ps := fd.Type.Params.List; len(ps) > 0 && isContextType(ps[0].Type) {
				form = "first"
				if strings.HasSuffix(fd.Name.Name, "Context") {
					form = "suffix"
				}
			}
			pkg.forms[recv] = append(pkg.forms[recv], form)
		}
	}
	clientPackages.Store(dir, pkg)
	return pkg
}

func namedType(t ast.Expr) string {
	switch x := t.(type) {
	case *ast.StarExpr:
		return namedType(x.X)
	case *ast.Ident:
		return x.Name
	case *ast.IndexExpr:
		return namedType(x.X)
	}
	return ""
}

func isContextType(t ast.Expr) bool {
	s, ok := t.(*ast.SelectorExpr)
	return ok && s.Sel.Name == "Context"
}
