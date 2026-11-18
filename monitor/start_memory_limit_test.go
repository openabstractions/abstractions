package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// TestConnectAndSevenZipStartsCarryNoMemoryLimit: the per-process memory limit of these starts was OA's own figure,
// and the unix supervision ruling (4e209898aa, 1a) removes it on every
// platform. The test reads the start sites in the source.
func TestConnectAndSevenZipStartsCarryNoMemoryLimit(t *testing.T) {
	for _, name := range []string{"claude_connection_command.go", "internal/setup/sevenzip.go"} {
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "ProcessMemoryLimit" {
					t.Errorf("%s sets ProcessMemoryLimit", name)
				}
			}
			return true
		})
	}
}
