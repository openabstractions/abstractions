package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// TestAccountPackageRootStandsOnlyWithOurSigner judges a package root in the
// person's own folder by the running OpenAbstractions' signer: a root whose
// program another publisher signed validly waits for the person's Keep, a
// root of ours stands, and a root of ours that an earlier catalogue pinned,
// as an update from 0.9.1.24 finds it, keeps its standing.
func TestAccountPackageRootStandsOnlyWithOurSigner(t *testing.T) {
	signed := filepath.Join(os.Getenv("ProgramFiles"), "Git", "cmd", "git.exe")
	if !product.Signed(signed) {
		t.Skipf("needs a program another publisher signed: %s", signed)
	}
	image, err := os.ReadFile(signed)
	if err != nil {
		t.Fatal(err)
	}
	_, declarations := newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", map[string][]byte{"invented-provider.exe": image})
	account := withCatalogEntries(t, entry)
	root, err := writePackageRoot(entry, archive, account)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "invented-provider.exe")
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}

	signedByRuntimeSigner(t)
	if p.packageStanding(program, "invented") {
		t.Fatal("a root another publisher signed stands without the person's Keep")
	}
	signedByRuntimeSigner(t, program)
	if !p.packageStanding(program, "invented") {
		t.Fatal("a root signed by the running OpenAbstractions' signer does not stand")
	}
	later := entry
	later.ManifestSHA256 = strings.Repeat("c", 64)
	later.EarlierManifestSHA256 = []string{entry.ManifestSHA256}
	engineCatalog = append(slices.DeleteFunc(slices.Clone(engineCatalog), func(e engineCatalogEntry) bool { return e.Name == "invented" }), later)
	if !p.packageStanding(program, "invented") {
		t.Fatal("a root of ours an earlier catalogue pinned lost its standing")
	}
}

// TestAccountPackageRootWaitsWhenItsFilesDifferFromItsManifest binds an
// account root's declaration.json and models.json to the SHA-256 its pinned
// oa-engine.json lists: an unchanged root of ours stands, a changed
// declaration.json or models.json waits for the person's Keep, and a root in
// the protected engines folder whose manifest lists no files stands as before.
func TestAccountPackageRootWaitsWhenItsFilesDifferFromItsManifest(t *testing.T) {
	tools, declarations := newInstallationDir(t)
	offers := []byte(`{"offers":[]}`)
	entry, archive := providerPackageArchive(t, "invented", map[string][]byte{packageOffersFile: offers})
	account := withCatalogEntries(t, entry)
	root, err := writePackageRoot(entry, archive, account)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "invented-provider.exe")
	var logged []string
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { logged = append(logged, err.Error()) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	signedByRuntimeSigner(t, program)
	if !p.packageStanding(program, "invented") {
		t.Fatalf("an unchanged root of ours does not stand: %v", logged)
	}
	for _, name := range []string{packageDeclarationFile, packageOffersFile} {
		path := filepath.Join(root, name)
		original, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(slices.Clone(original), ' '), 0o600); err != nil {
			t.Fatal(err)
		}
		logged = nil
		if p.packageStanding(program, "invented") {
			t.Fatalf("a root whose %s changed stands without the person's Keep", name)
		}
		if !slices.ContainsFunc(logged, func(l string) bool { return strings.Contains(l, "waits for your Keep") && strings.Contains(l, name) }) {
			t.Fatalf("no log line names %s: %v", name, logged)
		}
		if err := os.WriteFile(path, original, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	protectedRoot := filepath.Join(tools, enginePackagesDir, "listed")
	if err := os.MkdirAll(protectedRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	unpinned, unpinnedArchive := providerPackageArchive(t, "listed", map[string][]byte{enginePackageManifest: manifestWithoutFiles(t, "listed")})
	staged, err := writePackageRoot(unpinned, unpinnedArchive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(staged)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if err := os.Rename(filepath.Join(staged, e.Name()), filepath.Join(protectedRoot, e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	listed := filepath.Join(protectedRoot, "listed-provider.exe")
	savedMachine, savedImage := standingInstallFolders, standingPackageImage
	t.Cleanup(func() { standingInstallFolders, standingPackageImage = savedMachine, savedImage })
	standingInstallFolders = func() []string { return []string{tools} }
	standingPackageImage = func(candidate string, protected bool) bool { return protected && candidate == listed }
	if !p.packageStanding(listed, "listed") {
		t.Fatalf("a protected root whose manifest lists no files lost its standing: %v", logged)
	}
}

// manifestWithoutFiles is the template's manifest for name with no
// package_files, as roots written before the field existed hold it.
func manifestWithoutFiles(t *testing.T, name string) []byte {
	template, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(template)
	if err != nil {
		t.Fatal(err)
	}
	m.Name, m.Version, m.PackageFiles = name, "1", nil
	return engine.Encode(m)
}

// TestAccountPackageProviderOfAnyServiceWaitsForKeep holds a package root's
// provider in the person's folder for the person's Keep whatever service it
// declares: a provider with no inference contract, whose program another
// publisher signed, waits as an engine does.
func TestAccountPackageProviderOfAnyServiceWaitsForKeep(t *testing.T) {
	_, declarations := newInstallationDir(t)
	facet := registration.ProviderFacet{Name: "storer", Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: "storer",
		Services: []string{"abstraction.job/job@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
		Resources: []string{}, Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{},
		Engines: []registration.EngineFact{}, Recipes: []registration.ModelRecipe{}}
	spec := registration.RegistrationSpec{Program: "storer-provider.exe", Providers: []registration.ProviderFacet{facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	entry, archive := providerPackageArchive(t, "storer", map[string][]byte{packageDeclarationFile: registration.EncodeRegistrationSpec(&spec)})
	account := withCatalogEntries(t, entry)
	if _, err := writePackageRoot(entry, archive, account); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	signedByRuntimeSigner(t)
	files := p.readPackageDeclarations(nil, nil, nil)
	if len(files) != 1 || files[0].Declaration.Name != "storer" {
		t.Fatalf("the account root's declarations: %+v", files)
	}
	if files[0].installationEngine() {
		t.Fatal("the fixture declares an inference contract")
	}
	if !p.awaitsApproval(files[0]) {
		t.Fatal("a package provider of another publisher with no inference contract registers without the person's Keep")
	}
}
