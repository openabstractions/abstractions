package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// An update from 0.9.0 removes the host program that `engine install`
// declared a package for. The next start withdraws that serve-package line,
// with one log line naming it and its folder; the package folder stays, and
// a line of another kind whose program is gone stays registered.
func TestUpdateWithdrawsAServePackageLineWithoutItsProgram(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	var logged []string
	p.report = func(err error) { logged = append(logged, err.Error()) }
	tools := t.TempDir()
	p.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.MkdirAll(p.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	host := filepath.Join(tools, "modelhostd.exe")
	other := filepath.Join(tools, "other-provider.exe")
	raw, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{host, other} {
		if err := os.WriteFile(program, raw, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	folder := filepath.Join(t.TempDir(), "engines", "packages", "llama.cpp-oa", "b10825")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	line := registry3LegacyFile("engine-llama-cpp-oa", host)
	line.Declaration.Arguments = []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", folder}
	line.Source = declarationSourceOperator
	registry3WriteLegacy(t, p.dir, line)
	kept := registry3LegacyFile("other-engine", other)
	kept.Source = declarationSourceOperator
	registry3WriteLegacy(t, p.dir, kept)
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := registry3Programs(t, d); len(rows) != 2 {
		t.Fatalf("0.9.0's registrations: %v", rows)
	}
	for _, name := range []string{line.Declaration.Name, kept.Declaration.Name} {
		if err := os.Remove(filepath.Join(p.dir, name+".json")); err != nil {
			t.Fatal(err)
		}
	}

	// The update removes both programs.
	for _, program := range []string{host, other} {
		if err := os.Remove(program); err != nil {
			t.Fatal(err)
		}
	}
	logged = nil
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := registry3Programs(t, d)
	if slices.ContainsFunc(rows, func(r string) bool { return identity.SamePathName(r, host) }) {
		t.Fatalf("the serve-package line of the gone host stays registered: %v", rows)
	}
	if !slices.ContainsFunc(rows, func(r string) bool { return identity.SamePathName(r, other) }) {
		t.Fatalf("a line of another kind was withdrawn: %v", rows)
	}
	var lines []string
	for _, l := range logged {
		if strings.Contains(l, "engine-llama-cpp-oa withdrawn") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], folder) {
		t.Fatalf("log lines %q", logged)
	}
	if _, err := os.Stat(folder); err != nil {
		t.Fatalf("the package folder went: %v", err)
	}
	logged = nil
	if p.withdrawServePackageLines(t.Context(), d) {
		t.Fatal("a second pass withdrew something")
	}
}
