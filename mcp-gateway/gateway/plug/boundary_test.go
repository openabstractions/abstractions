package plug

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// boundaryTypes are the types a Host method or boundary record may use: the
// ones a Thrift definition of the same service expresses directly.
var boundaryTypes = map[string]bool{
	"string": true, "bool": true, "error": true, "[]byte": true, "[]string": true,
	"context.Context": true, "messages.ChatBinding": true,
	"Program": true, "Turn": true, "*Resume": true, "Command": true, "Connection": true,
}

var boundaryRecords = map[string]bool{"Program": true, "Turn": true, "Resume": true, "Command": true, "Connection": true}

func typeText(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		return typeText(t.X) + "." + t.Sel.Name
	case *ast.StarExpr:
		return "*" + typeText(t.X)
	case *ast.ArrayType:
		if t.Len == nil {
			return "[]" + typeText(t.Elt)
		}
	}
	return "unsupported"
}

// TestBoundaryIsThriftReady refuses a type in Host's methods or in the
// boundary records that a Thrift service could not carry as it is.
func TestBoundaryIsThriftReady(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "plug.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	check := func(where string, fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, f := range fields.List {
			if text := typeText(f.Type); !boundaryTypes[text] {
				t.Errorf("%s uses %s, outside the Thrift-ready boundary", where, text)
			}
		}
	}
	seen := 0
	ast.Inspect(file, func(n ast.Node) bool {
		spec, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}
		switch body := spec.Type.(type) {
		case *ast.InterfaceType:
			if spec.Name.Name == "Host" {
				seen++
				for _, m := range body.Methods.List {
					fn := m.Type.(*ast.FuncType)
					check("Host."+m.Names[0].Name, fn.Params)
					check("Host."+m.Names[0].Name, fn.Results)
				}
			}
		case *ast.StructType:
			if boundaryRecords[spec.Name.Name] {
				seen++
				check(spec.Name.Name, body.Fields)
			}
		}
		return true
	})
	if seen != 1+len(boundaryRecords) {
		t.Fatalf("found %d of the boundary's %d declarations", seen, 1+len(boundaryRecords))
	}
}
