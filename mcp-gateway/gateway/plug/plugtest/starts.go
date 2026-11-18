package plugtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// processStarts are the functions that start a process, by import path and
// name: os/exec's commands, os.StartProcess, and the system calls under it.
var processStarts = map[string]bool{
	"os/exec.Command": true, "os/exec.CommandContext": true,
	"os.StartProcess":      true,
	"syscall.StartProcess": true, "syscall.ForkExec": true, "syscall.Exec": true,
	"syscall.CreateProcess": true, "syscall.CreateProcessAsUser": true,
	"golang.org/x/sys/windows.CreateProcess": true, "golang.org/x/sys/windows.CreateProcessAsUser": true,
	"golang.org/x/sys/unix.Exec": true,
}

// StartsOnlyThroughRunCommand fails t when a Go source file of the module
// at dir, tests and testdata left aside, starts a process itself: a call of
// os/exec's Command or CommandContext, os.StartProcess or a system call that
// starts a process, under any import name including a dot import, or an
// os/exec.Cmd it builds as a value. A plug starts its agent program only
// through plug.RunCommand, which holds the file and checks its publisher.
// A folder holding its own go.mod is another module and is left aside.
func StartsOnlyThroughRunCommand(t testing.TB, dir string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := e.Name()
		if e.IsDir() {
			if path == dir {
				return nil
			}
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		return scanStarts(t, path)
	})
	if err != nil {
		t.Fatal(err)
	}
}

// scanStarts reports each process start in the Go file at path.
func scanStarts(t testing.TB, path string) error {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return err
	}
	names := map[string]string{}
	var dotted []string
	for _, spec := range file.Imports {
		imported, _ := strconv.Unquote(spec.Path.Value)
		local := filepath.Base(imported)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == "." {
			dotted = append(dotted, imported)
			continue
		}
		names[local] = imported
	}
	qualified := func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.SelectorExpr:
			if pkg, ok := e.X.(*ast.Ident); ok && names[pkg.Name] != "" {
				return names[pkg.Name] + "." + e.Sel.Name
			}
		case *ast.Ident:
			for _, imported := range dotted {
				if processStarts[imported+"."+e.Name] || imported+"."+e.Name == "os/exec.Cmd" {
					return imported + "." + e.Name
				}
			}
		}
		return ""
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if name := qualified(n.Fun); processStarts[name] {
				t.Errorf("%s calls %s: start the agent program through plug.RunCommand", path, name)
			}
			// new(exec.Cmd)
			if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "new" && len(n.Args) == 1 && qualified(n.Args[0]) == "os/exec.Cmd" {
				t.Errorf("%s builds an os/exec.Cmd: start the agent program through plug.RunCommand", path)
			}
		case *ast.CompositeLit:
			if qualified(n.Type) == "os/exec.Cmd" {
				t.Errorf("%s builds an os/exec.Cmd: start the agent program through plug.RunCommand", path)
			}
		case *ast.ValueSpec:
			if n.Type != nil && qualified(n.Type) == "os/exec.Cmd" {
				t.Errorf("%s declares an os/exec.Cmd value: start the agent program through plug.RunCommand", path)
			}
		}
		return true
	})
	return nil
}
