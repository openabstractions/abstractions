package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// A package root's own provider line also begins with serve-package. While
// `engine install` replaces its program, or while the drive of its root is
// away, the program is missing; the line, with the person's hosted models
// and Keep, stays registered.
func TestAPackageRootsServeLineStaysWhileItsProgramIsMissing(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	p.report = func(err error) { t.Log(err) }
	tools := t.TempDir()
	p.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.MkdirAll(p.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "engines", "roots", "invented")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	gap := filepath.Join(root, "invented-provider.exe")
	if err := os.WriteFile(gap, raw(t, self), 0o700); err != nil {
		t.Fatal(err)
	}
	away := absentDriveProgram(t)
	for _, c := range []struct{ name, program string }{{"engine-invented", gap}, {"engine-away", away}} {
		line := registry3LegacyFile(c.name, c.program)
		line.Declaration.Arguments = []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", filepath.Dir(c.program)}
		line.Source = declarationSourceOperator
		registry3WriteLegacy(t, p.dir, line)
	}
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if rows := registry3Programs(t, d); len(rows) != 2 {
		t.Fatalf("the package roots' registrations: %v", rows)
	}
	for _, name := range []string{"engine-invented", "engine-away"} {
		if err := os.Remove(filepath.Join(p.dir, name+".json")); err != nil {
			t.Fatal(err)
		}
	}
	// engine install replaces the program; for a moment it is missing.
	if err := os.Remove(gap); err != nil {
		t.Fatal(err)
	}
	if err := p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := registry3Programs(t, d)
	for _, program := range []string{gap, away} {
		if !slices.ContainsFunc(rows, func(r string) bool { return identity.SamePathName(r, program) }) {
			t.Fatalf("the package root's line of %s was withdrawn: %v", program, rows)
		}
	}
}

func raw(t *testing.T, path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// absentDriveProgram is a program path on a drive letter this PC does
// not have.
func absentDriveProgram(t *testing.T) string {
	for letter := 'Z'; letter >= 'D'; letter-- {
		drive := string(letter) + ":" + string(filepath.Separator)
		if _, err := os.Stat(drive); err != nil {
			return filepath.Join(drive, "engines", "invented", "invented-provider.exe")
		}
	}
	t.Skip("every drive letter is in use")
	return ""
}
