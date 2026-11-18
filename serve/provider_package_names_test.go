package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// In a person-writable tools folder, a second package that declares a name
// an installed package holds waits, with one line naming its declaration
// file and the holder; the holder keeps its standing, also after a restart.
// Two packages that arrive together with one name are both left out.
func TestASecondPackageOfOneNameWaits(t *testing.T) {
	p, _, self := registry3LegacyFixture(t)
	tools, signed := packageFixture(t, p)
	var reports []string
	p.report = func(err error) { reports = append(reports, err.Error()) }
	first := placePackage(t, tools, "acme", self, packageDeclaration("acme-chat", "acme-provider.exe"))
	*signed = append(*signed, first)
	if files := p.readPackageDeclarations(nil, nil, nil); len(files) != 1 || !p.packageStanding(first, "acme-chat") {
		t.Fatalf("the first package: %+v", files)
	}
	later := placePackage(t, tools, "zeta", self, packageDeclaration("acme-chat", "zeta-provider.exe"))
	*signed = append(*signed, later)
	reports = nil
	files := p.readPackageDeclarations(nil, nil, nil)
	if len(files) != 1 || files[0].Declaration.Program != first {
		t.Fatalf("with a second package of the name: %+v (%q)", files, reports)
	}
	want := filepath.Join(filepath.Dir(later), packageDeclarationFile)
	if !slices.ContainsFunc(reports, func(r string) bool { return strings.Contains(r, want) && strings.Contains(r, first) }) {
		t.Fatalf("no line names %s and %s: %q", want, first, reports)
	}
	restarted := &runtimeProviders{dir: p.dir, installation: p.installation, report: func(error) {},
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	if files := restarted.readPackageDeclarations(nil, nil, nil); len(files) != 1 || files[0].Declaration.Program != first {
		t.Fatalf("after a restart: %+v", files)
	}

	fresh := &runtimeProviders{dir: filepath.Join(t.TempDir(), "providers"), installation: p.installation, report: func(error) {},
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	if files := fresh.readPackageDeclarations(nil, nil, nil); len(files) != 0 {
		t.Fatalf("two packages that arrive together both stand: %+v", files)
	}
}
