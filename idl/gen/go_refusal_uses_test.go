package main

import (
	"bytes"
	"go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const rightsAPI = "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"

func TestCurrentOARightsEnumRefusalRecognition(t *testing.T) {
	root, err := repoRoot("fixture.go")
	if err != nil {
		t.Skip("the private OA workspace is outside this standalone generator checkout")
	}
	catalogue := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.go")
	files, err := catalogue.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range strings.Split(string(files), "\x00") {
		if path == "" || strings.HasSuffix(path, "_test.go") {
			continue
		}
		source, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(path, err)
		}
		if !bytes.Contains(source, []byte(rightsAPI)) {
			continue
		}
		lines, err := apiRefusalChecksOnDirectEnumCalls(source)
		if err != nil {
			t.Fatal(path, err)
		}
		for _, line := range lines {
			t.Errorf("%s:%d: recognize the leaf refusal from the direct Rights enum method", path, line)
		}
	}
}

func TestRightsEnumRefusalSourceGuard(t *testing.T) {
	const imports = `package sample
import (
	"github.com/openabstractions/abstraction-rights/go/abstraction/rights/refusal"
	w "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	e "errors"
)
func example() {
	var ask w.RefusalAsk
	var apiError *w.Refusal
	var leafError *refusal.Refusal
`
	for _, test := range []struct {
		name, body string
		find       bool
	}{
		{"direct unmarshal", `_ = e.As(ask.UnmarshalJSON(nil), &apiError)`, true},
		{"one short marshal binding", `_, err := w.RefusalDecision(0).MarshalJSON(); _ = e.As(err, &apiError)`, true},
		{"leaf target", `_ = e.As(ask.UnmarshalText(nil), &leafError)`, false},
		{"named codec", `_, err := w.DecodeRefusalDetail(nil); _ = e.As(err, &apiError)`, false},
		{"reassigned short binding", `_, err := ask.MarshalText(); _, err = w.DecodeRefusalDetail(nil); _ = e.As(err, &apiError)`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			lines, err := apiRefusalChecksOnDirectEnumCalls([]byte(imports + test.body + "\n}"))
			if err != nil || (len(lines) > 0) != test.find {
				t.Fatalf("source guard returned %v, %v", lines, err)
			}
		})
	}
}

// Recognize direct text/JSON enum calls passed to errors.As or held by one
// unreassigned short declaration. This guard checks those source forms and
// leaves propagation through other expressions, functions and assignments to review.
func apiRefusalChecksOnDirectEnumCalls(source []byte) ([]int, error) {
	set := gotoken.NewFileSet()
	file, err := goparser.ParseFile(set, "source.go", source, 0)
	if err != nil {
		return nil, err
	}
	var api, errorsPkg string
	for _, spec := range file.Imports {
		p, _ := strconv.Unquote(spec.Path.Value)
		name := filepath.Base(p)
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch p {
		case rightsAPI:
			api = name
		case "errors":
			errorsPkg = name
		}
	}
	if api == "" || errorsPkg == "" {
		return nil, nil
	}
	writes := map[*ast.Object]int{}
	ast.Inspect(file, func(node ast.Node) bool {
		if assignment, ok := node.(*ast.AssignStmt); ok {
			for _, left := range assignment.Lhs {
				if id, ok := left.(*ast.Ident); ok && id.Obj != nil {
					writes[id.Obj]++
				}
			}
		}
		return true
	})
	var lines []int
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || goQualifiedName(call.Fun, errorsPkg) != "As" || len(call.Args) != 2 ||
			!addressesNamedError(call.Args[1], api) {
			return true
		}
		if fromDirectRightsEnum(call.Args[0], api, writes) {
			lines = append(lines, set.Position(call.Pos()).Line)
		}
		return true
	})
	return lines, nil
}

func goQualifiedName(expr ast.Expr, pkg string) string {
	sel, ok := ast.Unparen(expr).(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok || id.Obj != nil || id.Name != pkg {
		return ""
	}
	return sel.Sel.Name
}

func addressesNamedError(expr ast.Expr, pkg string) bool {
	address, ok := ast.Unparen(expr).(*ast.UnaryExpr)
	if !ok || address.Op != gotoken.AND {
		return false
	}
	id, ok := ast.Unparen(address.X).(*ast.Ident)
	if !ok || id.Obj == nil {
		return false
	}
	binding, ok := id.Obj.Decl.(*ast.ValueSpec)
	if !ok {
		return false
	}
	pointer, ok := binding.Type.(*ast.StarExpr)
	return ok && goQualifiedName(pointer.X, pkg) == "Refusal"
}

func fromDirectRightsEnum(expr ast.Expr, pkg string, writes map[*ast.Object]int) bool {
	result := 0
	if id, ok := ast.Unparen(expr).(*ast.Ident); ok {
		if id.Obj == nil || writes[id.Obj] != 1 {
			return false
		}
		decl, ok := id.Obj.Decl.(*ast.AssignStmt)
		if !ok || len(decl.Rhs) != 1 {
			return false
		}
		for i, lhs := range decl.Lhs {
			if bound, ok := lhs.(*ast.Ident); ok && bound.Obj == id.Obj {
				result = i
				break
			}
		}
		expr = decl.Rhs[0]
	}
	call, ok := ast.Unparen(expr).(*ast.CallExpr)
	if !ok {
		return false
	}
	method, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || !directRightsEnumReceiver(method.X, pkg) {
		return false
	}
	switch method.Sel.Name {
	case "MarshalJSON", "MarshalText":
		return result == 1
	case "UnmarshalJSON", "UnmarshalText":
		return result == 0
	}
	return false
}

func directRightsEnumReceiver(expr ast.Expr, pkg string) bool {
	expr = ast.Unparen(expr)
	var declared ast.Expr
	switch value := expr.(type) {
	case *ast.CallExpr:
		declared = value.Fun
	case *ast.Ident:
		if value.Obj == nil {
			return false
		}
		switch binding := value.Obj.Decl.(type) {
		case *ast.ValueSpec:
			declared = binding.Type
		case *ast.Field:
			declared = binding.Type
		}
	case *ast.UnaryExpr:
		return value.Op == gotoken.AND && directRightsEnumReceiver(value.X, pkg)
	case *ast.SelectorExpr:
		member := goQualifiedName(value, pkg)
		return strings.HasPrefix(member, "RefusalDecision") || strings.HasPrefix(member, "RefusalAsk")
	}
	if pointer, ok := declared.(*ast.StarExpr); ok {
		declared = pointer.X
	}
	if declared == nil {
		return false
	}
	name := goQualifiedName(declared, pkg)
	return name == "RefusalDecision" || name == "RefusalAsk"
}
