package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// One directory owner controls raw release. The cleanup path drains pending
// Asks retirements, while projections under another owner release only the lock.
func directoryRawUnlocks(sources map[string]string) ([]token.Position, error) {
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	fields := map[string]map[string]string{}
	returns := map[string]string{}
	var typeName func(ast.Expr) string
	typeName = func(e ast.Expr) string {
		switch v := e.(type) {
		case *ast.Ident:
			return v.Name
		case *ast.StarExpr:
			return typeName(v.X)
		}
		return ""
	}
	for name, source := range sources {
		f, err := parser.ParseFile(fset, name, source, 0)
		if err != nil {
			return nil, err
		}
		files[name] = f
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Type.Results != nil && len(fn.Type.Results.List) > 0 {
				returns[fn.Name.Name] = typeName(fn.Type.Results.List[0].Type)
			}
			group, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range group.Specs {
				named, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				body, ok := named.Type.(*ast.StructType)
				if !ok {
					continue
				}
				members := map[string]string{}
				for _, field := range body.Fields.List {
					for _, n := range field.Names {
						members[n.Name] = typeName(field.Type)
					}
				}
				fields[named.Name.Name] = members
			}
		}
	}
	var bad []token.Position
	for name, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			types := map[*ast.Object]string{}
			bind := func(list *ast.FieldList) {
				if list != nil {
					for _, f := range list.List {
						for _, n := range f.Names {
							types[n.Obj] = typeName(f.Type)
						}
					}
				}
			}
			bind(fn.Recv)
			bind(fn.Type.Params)
			var infer func(ast.Expr) string
			infer = func(e ast.Expr) string {
				switch v := e.(type) {
				case *ast.Ident:
					return types[v.Obj]
				case *ast.SelectorExpr:
					return fields[infer(v.X)][v.Sel.Name]
				case *ast.UnaryExpr:
					return infer(v.X)
				case *ast.ParenExpr:
					return infer(v.X)
				case *ast.CompositeLit:
					return typeName(v.Type)
				case *ast.CallExpr:
					if id, ok := v.Fun.(*ast.Ident); ok {
						if id.Name == "new" && len(v.Args) == 1 {
							return typeName(v.Args[0])
						}
						return returns[id.Name]
					}
				}
				return ""
			}
			// Iterate aliases so declaration order inside closures cannot hide a raw
			// directory release. Objects preserve lexical shadowing of local names.
			for pass := 0; pass < 4; pass++ {
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					switch n := node.(type) {
					case *ast.FuncLit:
						bind(n.Type.Params)
					case *ast.ValueSpec:
						for i, id := range n.Names {
							if n.Type != nil {
								types[id.Obj] = typeName(n.Type)
							} else if i < len(n.Values) {
								types[id.Obj] = infer(n.Values[i])
							}
						}
					case *ast.AssignStmt:
						for i, left := range n.Lhs {
							if id, ok := left.(*ast.Ident); ok && i < len(n.Rhs) {
								if t := infer(n.Rhs[i]); t != "" {
									types[id.Obj] = t
								}
							}
						}
					}
					return true
				})
			}
			fileName := filepath.Base(name)
			methodName := fn.Name.Name
			directoryMethod := fn.Recv != nil && typeName(fn.Recv.List[0].Type) == "applicationDirectory"
			rawOwner := directoryMethod && fileName == "applications.go" && methodName == "releaseDirectoryLock"
			receiver := ""
			if fn.Recv != nil {
				receiver = typeName(fn.Recv.List[0].Type)
			}
			releaseCaller := directoryReleaseCallers[fileName+":"+receiver+"."+methodName]
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				method, ok := node.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch method.Sel.Name {
				case "Unlock":
					if mu, ok := method.X.(*ast.SelectorExpr); ok && mu.Sel.Name == "mu" && infer(mu.X) == "applicationDirectory" && !rawOwner {
						bad = append(bad, fset.Position(method.Pos()))
					}
				case "releaseDirectoryLock":
					if infer(method.X) == "applicationDirectory" && !releaseCaller {
						bad = append(bad, fset.Position(method.Pos()))
					}
				}
				return true
			})
		}
	}
	return bad, nil
}

// directoryReleaseCallers release the directory mutex without draining
// queued agent-update retirements: admission and the fenced unlock owner,
// and read-only projections and checks that queue no retirement, some under
// Book or provider custody, and the Apps page redraw, which takes the
// directory only to wake its readers. A directory edit releases through
// unlock.
var directoryReleaseCallers = map[string]bool{
	"app_connections.go:applicationDirectory.oweConnectionsRedraw":                   true,
	"applications.go:applicationDirectory.lock":                                      true,
	"applications.go:applicationDirectory.unlockWithProviderFence":                   true,
	"registry_v3_authority.go:applicationDirectory.programProviderSnapshotWithHolds": true,
	"registry_v3_authority.go:applicationDirectory.checkProgramHostRemoval":          true,
	"registry_v3_keep.go:applicationDirectory.checkProgramRemoval":                   true,
	"registry_v3_legacy_edit.go:applicationDirectory.checkLegacyHostRemoval":         true,
	"registry_v3_offers.go:applicationDirectory.readOfferRegistration":               true,
	"application_offer_plan.go:applicationDirectory.readModelOfferPlanOnce":          true,
	"application_offer_reservation.go:applicationDirectory.reserveModelOffer":        true,
	"provider_turn_on.go:runtimeProviders.turnOnOffListLocked":                       true,
	"runtime_program_review.go:applicationDirectory.programReviewPredecessorCurrent": true,
	"runtime_host_bindings.go:runtimeProviders.takenHostBindings":                    true,
}

func TestApplicationDirectoryUnlockHasOneSourceOwner(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source unavailable")
	}
	// A build with -trimpath records a module path here; go test runs in the
	// package folder, which then stands in for it.
	root := filepath.Dir(source)
	if !filepath.IsAbs(root) {
		root = "."
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		sources[entry.Name()] = string(raw)
	}
	bad, err := directoryRawUnlocks(sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Fatalf("applicationDirectory mutex release bypasses its owner: %v", bad)
	}
}

func TestApplicationDirectoryUnlockGuardRejectsNewReadersAndAliases(t *testing.T) {
	fixtures := map[string]string{
		"reader":           "func read(d *applicationDirectory){d.mu.Unlock()}",
		"receiver":         "func(d *applicationDirectory) read(){d.mu.Unlock()}",
		"alias":            "func read(d *applicationDirectory){alias:=d;alias.mu.Unlock()}",
		"field":            "type holder struct{directory *applicationDirectory};func read(h *holder){h.directory.mu.Unlock()}",
		"raw method value": "func read(d *applicationDirectory){release:=d.mu.Unlock; release()}",
		"release shortcut": "func read(d *applicationDirectory){alias:=d;alias.releaseDirectoryLock()}",
		"release value":    "func read(d *applicationDirectory){release:=d.releaseDirectoryLock; release()}",
		"misplaced owner":  "func(d *applicationDirectory) programProviderSnapshot(){d.releaseDirectoryLock()}",
	}
	for name, body := range fixtures {
		t.Run(name, func(t *testing.T) {
			bad, err := directoryRawUnlocks(map[string]string{"reader.go": "package main\n" + body})
			if err != nil || len(bad) != 1 {
				t.Fatal(bad, err)
			}
		})
	}
	allowed := map[string]string{
		"applications.go":           "package main;func(d *applicationDirectory) releaseDirectoryLock(){d.mu.Unlock()};func(d *applicationDirectory) lock(){d.releaseDirectoryLock()};func(d *applicationDirectory) unlockWithProviderFence(){d.releaseDirectoryLock()}",
		"registry_v3_authority.go":  "package main;func(d *applicationDirectory) programProviderSnapshotWithHolds(){defer d.releaseDirectoryLock()}",
		"runtime_program_review.go": "package main;func(d *applicationDirectory) programReviewPredecessorCurrent(){defer d.releaseDirectoryLock()}",
		"other.go":                  "package main;type other struct{};func read(d *other){d.mu.Unlock()}",
	}
	if bad, err := directoryRawUnlocks(allowed); err != nil || len(bad) != 0 {
		t.Fatal(bad, err)
	}
}
