package main

import (
	"context"
	"path/filepath"
	"runtime"
	"testing"
)

// A registered title that reads as OpenAbstractions' own requester words
// is not shown; the program reads by its file title.
func TestARegisteredTitleCannotReadAsOpenAbstractions(t *testing.T) {
	at := func(name string) string { return filepath.Join(fixtureProgramFolder, name) }
	c := &rightsChanges{title: func(_ context.Context, program string) (string, error) {
		return map[string]string{at("panel.exe"): "the OpenAbstractions Panel", at("cli.exe"): "The Command-Line",
			at("open.exe"): "My Open Abstractions", at("zero.exe"): "the 0penAbstractions Panel",
			at("cyr.exe"): "the OpеnАbstractions Panel", at("unknown.exe"): "An Unknown-Program", at("claude.exe"): "Claude"}[program], nil
	}}
	for program, want := range map[string]string{at("panel.exe"): "panel.exe", at("cli.exe"): "cli.exe",
		at("open.exe"): "open.exe", at("zero.exe"): "zero.exe", at("cyr.exe"): "cyr.exe", at("unknown.exe"): "unknown.exe",
		at("claude.exe"): "Claude"} {
		if got := c.appWords(t.Context(), program); got != want {
			t.Errorf("%s reads %q, want %q", program, got, want)
		}
	}
}

// fixtureProgramFolder is an absolute folder on this system for programs
// the test names and never runs.
var fixtureProgramFolder = map[bool]string{true: `C:\a`, false: "/a"}[runtime.GOOS == "windows"]

// A request a script raises through a shared interpreter, the Python
// launcher included, names "a script" and never the interpreter's file.
func TestAScriptsRequestNamesNoInterpreter(t *testing.T) {
	c := &rightsChanges{title: func(context.Context, string) (string, error) { return "Python", nil }}
	for _, name := range []string{"py.exe", "python3.12.exe", "node.exe"} {
		if got := c.appWords(t.Context(), filepath.Join(fixtureProgramFolder, name)); got != "a script" {
			t.Errorf("%s reads %q, want a script", name, got)
		}
	}
}
