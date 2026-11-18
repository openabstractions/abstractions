package main

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheModelServerTestEngineIsTheLlamaProvidersOwn compares the model
// server library's test engine, which its own tests launch, with the
// llama.cpp provider's words and package manifest: Go files as code
// (sameGoCode), the others byte for byte, so the library's tests exercise
// what that provider ships.
func TestTheModelServerTestEngineIsTheLlamaProvidersOwn(t *testing.T) {
	copyDir := privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go", "internal", "llamatest")
	provider := privateInput(t, "..", "adopters", "llamacpp")
	for name, own := range map[string]string{
		"words.go":           "words.go",
		"engineargs.go":      "engineargs.go",
		"engineprofile.json": "engineprofile.json",
		"oa-engine.json":     filepath.Join("manifest", "oa-engine.json"),
	} {
		if strings.HasSuffix(name, ".go") {
			sameGoCode(t, filepath.Join(copyDir, name), filepath.Join(provider, own))
			continue
		}
		ours, err := os.ReadFile(filepath.Join(provider, own))
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := os.ReadFile(filepath.Join(copyDir, name))
		if err != nil {
			t.Fatal(err)
		}
		lf := func(b []byte) []byte { return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")) }
		if !bytes.Equal(lf(ours), lf(theirs)) {
			t.Errorf("%s differs from the provider's %s", filepath.Join(copyDir, name), own)
		}
	}
}

// TestTheModelHostTestSetsAreTheSdcppProvidersOwn compares the model host
// library's test sets with the sd.cpp provider's sets as code (sameGoCode). The
// library's video tests launch what that provider ships.
func TestTheModelHostTestSetsAreTheSdcppProvidersOwn(t *testing.T) {
	copyFile := privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go", "internal", "sdcpptest", "sets.go")
	own := privateInput(t, "..", "adopters", "sdcpp", "sets.go")
	sameGoCode(t, copyFile, own)
}

// sameGoCode fails t when the Go files copyFile and own differ as code:
// comments, the package name and the case of names aside, since a library's
// tests in other packages read a copy by exported names.
func sameGoCode(t *testing.T, copyFile, own string) {
	t.Helper()
	code := func(path string) string {
		t.Helper()
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		f.Name.Name = "copy"
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				id.Name = strings.ToLower(id.Name)
			}
			return true
		})
		var out bytes.Buffer
		if err := printer.Fprint(&out, fset, f); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	theirs, ours := strings.Split(code(copyFile), "\n"), strings.Split(code(own), "\n")
	for i := range min(len(theirs), len(ours)) {
		if theirs[i] != ours[i] {
			t.Fatalf("%s differs from %s at line %d: %q, %q", copyFile, own, i+1, theirs[i], ours[i])
		}
	}
	if len(theirs) != len(ours) {
		t.Errorf("%s differs from %s in length", copyFile, own)
	}
}
