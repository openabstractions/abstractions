package main

import (
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// packageFixture is a per-user tools folder, which the person's programs
// write, holding the installation's declarations folder and the engine
// packages folder. signed are the package programs the image check passes,
// as Windows verifies a signature from any publisher.
func packageFixture(t *testing.T, p *runtimeProviders) (tools string, signed *[]string) {
	t.Helper()
	tools = t.TempDir()
	if err := os.MkdirAll(filepath.Join(tools, oasetup.InstallationDeclarationsDir), 0o700); err != nil {
		t.Fatal(err)
	}
	p.installation = filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	signed = &[]string{}
	standingPackageImage = func(program string, protected bool) bool {
		return !protected && slices.Contains(*signed, program)
	}
	signedByRuntimeSigner(t)
	imageIsOurs(t, true)
	return tools, signed
}

// placePackage writes the package root tools\engines\<pkg>\ with a copy of
// image as its program and declaration as its declaration.json. It returns
// the program's path.
func placePackage(t *testing.T, tools, pkg, image string, declaration providerFile) string {
	t.Helper()
	root := filepath.Join(tools, enginePackagesDir, pkg)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, declaration.Declaration.Program)
	if _, err := os.Stat(program); err != nil {
		copyProgram(t, image, program)
	}
	raw, err := json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return program
}

func packageDeclaration(name, program string) providerFile {
	return registry3LegacyFile(name, shippedFixtureProgram(program))
}

// An engine package from another publisher registers as the installation
// places it: no question, enabled, with product standing.
func TestEnginePackageRegistersWithProductStanding(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	tools, signed := packageFixture(t, p)
	program := placePackage(t, tools, "acme", self, packageDeclaration("acme-chat", "acme-provider.exe"))
	*signed = append(*signed, program)
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "acme-chat"}
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, facet) })
	if i < 0 {
		t.Fatal("the package's declaration did not register")
	}
	if rows[i].State != registration.StateEnabled || rows[i].Source != registration.SourceInstallation || !product.SameProgram(rows[i].Spec.Program, program) {
		t.Fatalf("the package registered waiting, off or elsewhere: %+v", rows[i])
	}
	installed := p.installedDeclarations(nil)
	j := slices.IndexFunc(installed, func(f providerFile) bool { return f.Declaration.Name == "acme-chat" })
	if j < 0 || p.standing(installed[j]) != wire.ProductStandingProduct {
		t.Fatal("the package's declaration has no product standing")
	}
	// Its own program declaring its name has standing; another program in
	// the same folder declaring that name has none.
	own := providerFile{Source: declarationSourceOperator, DeclaredBy: program, Declaration: providerDeclaration{Name: "acme-chat", Program: program}}
	if !p.shippedProvider(own) {
		t.Error("the package's program declaring its own name has no standing")
	}
	other := filepath.Join(tools, shippedFixtureProgram("other.exe"))
	copyProgram(t, self, other)
	*signed = append(*signed, other)
	for _, f := range []providerFile{
		{Source: declarationSourceOperator, DeclaredBy: other, Declaration: providerDeclaration{Name: "acme-chat", Program: other}},
		{Source: declarationSourceOperator, DeclaredBy: other, Declaration: providerDeclaration{Name: "acme-chat", Program: program}},
	} {
		if p.shippedProvider(f) {
			t.Errorf("a program outside the package claiming its name has standing: %+v", f)
		}
	}
	// An unsigned image in the person's folder has none.
	*signed = nil
	if p.shippedProvider(installed[j]) {
		t.Error("an unsigned package program in a user-writable folder has product standing")
	}
}

// A damaged, too new, duplicate or linked package is left out, and each
// other package stays. A package whose folder goes withdraws its
// declaration.
func TestEnginePackagesReadAlone(t *testing.T) {
	p, _, self := registry3LegacyFixture(t)
	tools, _ := packageFixture(t, p)
	placePackage(t, tools, "good", self, packageDeclaration("good-chat", "good.exe"))
	placePackage(t, tools, "twin-a", self, packageDeclaration("twin", "a.exe"))
	placePackage(t, tools, "twin-b", self, packageDeclaration("twin", "b.exe"))
	newer := packageDeclaration("newer", "n.exe")
	newer.Version = providerFileVersion + 1
	placePackage(t, tools, "newer", self, newer)
	damaged := filepath.Join(tools, enginePackagesDir, "damaged")
	if err := os.MkdirAll(damaged, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(damaged, packageDeclarationFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	escape := packageDeclaration("escape", "x.exe")
	escape.Declaration.Program = filepath.Join("..", "good", shippedFixtureProgram("good.exe"))
	placePackageRaw(t, tools, "escape", escape)
	linked := filepath.Join(tools, enginePackagesDir, "linked")
	if err := os.Symlink(filepath.Join(tools, enginePackagesDir, "good"), linked); err != nil {
		t.Log("no link made:", err)
	}
	names := func() []string {
		var out []string
		for _, f := range p.installedDeclarations(nil) {
			out = append(out, f.Declaration.Name)
		}
		return out
	}
	if got := names(); !slices.Equal(got, []string{"good-chat"}) {
		t.Fatalf("installation reading = %v, want only good-chat", got)
	}
	if err := os.RemoveAll(filepath.Join(tools, enginePackagesDir, "good")); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 0 {
		t.Fatalf("a removed package still declares: %v", got)
	}
}

func placePackageRaw(t *testing.T, tools, pkg string, declaration providerFile) {
	t.Helper()
	root := filepath.Join(tools, enginePackagesDir, pkg)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(declaration)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Without the component table's rows for the model host and the PyTorch
// provider, a package declaring modelhost has product standing from its
// package root alone.
func TestModelHostPackageStandsWithoutComponentRows(t *testing.T) {
	p, _, self := registry3LegacyFixture(t)
	tools, signed := packageFixture(t, p)
	withoutComponentRows(t, "modelhostd", "pytorchd")
	program := placePackage(t, tools, "llamacpp", self, packageDeclaration(modelHostName, "llamacpp-provider.exe"))
	*signed = append(*signed, program)
	installed := p.installedDeclarations(nil)
	if len(installed) != 1 || !p.shippedProvider(installed[0]) {
		t.Fatalf("the modelhost package has no standing without the component rows: %+v", installed)
	}
	if standingShipsProvider(filepath.Join(tools, shippedFixtureProgram("modelhostd.exe")), modelHostName) {
		t.Fatal("the rows were not taken out")
	}
}

// withoutComponentRows makes standing read the component table without the
// rows of the given programs.
func withoutComponentRows(t *testing.T, programs ...string) {
	t.Helper()
	savedShips, savedLists := standingShipsProvider, standingListsDeclarer
	t.Cleanup(func() { standingShipsProvider, standingListsDeclarer = savedShips, savedLists })
	removed := func(program string) bool {
		return slices.ContainsFunc(programs, func(stem string) bool {
			return product.SameProgram(program, filepath.Join(filepath.Dir(program), shippedFixtureProgram(stem+".exe")))
		})
	}
	standingShipsProvider = func(program, name string) bool { return !removed(program) && savedShips(program, name) }
	standingListsDeclarer = func(program, name, component string) bool {
		return !removed(program) && savedLists(program, name, component)
	}
}
