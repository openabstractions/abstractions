//go:build windows

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// providerPackageArchive zips a package root of an invented engine: the
// provider program, declaration.json and oa-engine.json. It returns the
// catalogue entry that pins it, with no URL, and the archive's path.
func providerPackageArchive(t *testing.T, name string, files map[string][]byte) (engineCatalogEntry, string) {
	t.Helper()
	template, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(template)
	if err != nil {
		t.Fatal(err)
	}
	m.Name, m.Version = name, "1"
	facet := registration.ProviderFacet{Name: name, Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: name,
		Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
		Resources: []string{}, Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{},
		Engines: []registration.EngineFact{{ID: name + "-engine", Name: "Invented Engine"}}, Recipes: []registration.ModelRecipe{}}
	spec := registration.RegistrationSpec{Program: name + "-provider.exe", Providers: []registration.ProviderFacet{facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	program, err := os.ReadFile(testProgram(t))
	if err != nil {
		t.Fatal(err)
	}
	all := map[string][]byte{packageDeclarationFile: registration.EncodeRegistrationSpec(&spec), name + "-provider.exe": program}
	for k, v := range files {
		all[k] = v
	}
	// The manifest pins the root's declaration.json and models.json, as
	// pack.py root writes it.
	m.PackageFiles = map[string]string{}
	for _, k := range []string{packageDeclarationFile, packageOffersFile} {
		if raw, ok := all[k]; ok {
			sum := sha256.Sum256(raw)
			m.PackageFiles[k] = hex.EncodeToString(sum[:])
		}
	}
	if _, given := all[enginePackageManifest]; !given {
		all[enginePackageManifest] = engine.Encode(m)
	}
	manifest := all[enginePackageManifest]
	archive := filepath.Join(t.TempDir(), name+"-1-windows-x64.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(out)
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range all {
			if !yield(k) {
				return
			}
		}
	}) {
		entry, err := w.Create(k)
		if err == nil {
			_, err = entry.Write(all[k])
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(w.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	var entry engineCatalogEntry
	entry.Name, entry.Version, entry.Publisher, entry.ManifestSHA256 = name, "1", "Invented", sum(manifest)
	entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256 = filepath.Base(archive), int64(len(raw)), sum(raw)
	return entry, archive
}

// withCatalogEntries adds entries to the engine catalogue and gives the
// account engine folder a test folder.
func withCatalogEntries(t *testing.T, entries ...engineCatalogEntry) string {
	t.Helper()
	savedCatalog, savedAccount := engineCatalog, accountEnginePackagesRoot
	t.Cleanup(func() { engineCatalog, accountEnginePackagesRoot = savedCatalog, savedAccount })
	engineCatalog = append(slices.Clone(savedCatalog), entries...)
	account := filepath.Join(t.TempDir(), "engines", accountPackagesDir)
	accountEnginePackagesRoot = func() (string, error) { return account, nil }
	return account
}

// TestEngineInstallWritesAProviderPackage installs an invented engine's
// package from a local copy into the account's engine folder and answers
// the folder and provider; a second run answers at once; a package with no
// copy and no URL exits with the sentence naming its file.
func TestEngineInstallWritesAProviderPackage(t *testing.T) {
	newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", nil)
	missing, _ := providerPackageArchive(t, "absent", nil)
	account := withCatalogEntries(t, entry, missing)

	install := func(args ...string) (installedPackageAnswer, string, error) {
		var output, diagnostics bytes.Buffer
		err := engineInstall(append(args, "--json"), &output, &diagnostics)
		var answer installedPackageAnswer
		if err == nil {
			if jerr := json.Unmarshal(output.Bytes(), &answer); jerr != nil {
				t.Fatalf("answer %q: %v", output.String(), jerr)
			}
		}
		return answer, diagnostics.String(), err
	}
	answer, diagnostics, err := install("invented", "--archive", archive)
	if err != nil {
		t.Fatalf("engine install: %v\n%s", err, diagnostics)
	}
	want := filepath.Join(account, "invented")
	if answer.Folder != want || answer.Provider != "invented" || !slices.Equal(answer.Providers, []string{"invented"}) || answer.Package != "invented" || answer.Version != "1" {
		t.Fatalf("answer %+v, want folder %s", answer, want)
	}
	for _, f := range []string{enginePackageManifest, packageDeclarationFile, "invented-provider.exe"} {
		if _, err := os.Stat(filepath.Join(want, f)); err != nil {
			t.Fatalf("the package root lacks %s: %v", f, err)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(account, ".*")); len(leftovers) != 0 {
		t.Fatalf("staging left behind: %q", leftovers)
	}
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	if again, diagnostics, err := install("invented"); err != nil || again.Folder != want {
		t.Fatalf("second engine install: %+v %v\n%s", again, err, diagnostics)
	}

	_, diagnostics, err = install("absent")
	if code := exitCode(err); code != exitPackageMissing || code == oasetup.ExitRefusedCall {
		t.Fatalf("exit %d (%v)", code, err)
	}
	if !strings.Contains(diagnostics, missing.Archive.Name) {
		t.Fatalf("the sentence names no file: %q", diagnostics)
	}
	if _, err := os.Stat(filepath.Join(account, "absent")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a root was written for the absent package: %v", err)
	}
}

// TestAccountPackageRootsStandAsInstalled reads account package roots: one
// the catalogue does not pin is left out, an unsigned image there has no
// standing, and a root whose name a protected package declares is left out
// while the protected one stays.
func TestAccountPackageRootsStandAsInstalled(t *testing.T) {
	tools, declarations := newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	if _, err := writePackageRoot(entry, archive, account); err != nil {
		t.Fatal(err)
	}
	// A folder no catalogue pin admits.
	stray := filepath.Join(account, "stray")
	if err := os.MkdirAll(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	var reports []string
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { reports = append(reports, err.Error()) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	files := p.readPackageDeclarations(nil, nil, nil)
	if len(files) != 1 || files[0].Declaration.Name != "invented" || files[0].PackageRoot != filepath.Join(account, "invented") {
		t.Fatalf("account roots read as %+v (%q)", files, reports)
	}
	if !slices.ContainsFunc(reports, func(r string) bool { return strings.Contains(r, "stray") }) {
		t.Fatalf("the stray folder was not reported: %q", reports)
	}
	if p.packageStanding(files[0].Declaration.Program, "invented") {
		t.Fatal("an unsigned image in the account folder has standing")
	}

	// A protected package of the same name wins; the account root alone is
	// left out.
	protected := filepath.Join(tools, enginePackagesDir, "mine")
	if err := os.MkdirAll(protected, 0o700); err != nil {
		t.Fatal(err)
	}
	copyProgram(t, testProgram(t), filepath.Join(protected, "invented-provider.exe"))
	raw, err := os.ReadFile(filepath.Join(account, "invented", packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(protected, packageDeclarationFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	reports = nil
	files = p.readPackageDeclarations(nil, nil, nil)
	if len(files) != 1 || files[0].PackageRoot != protected {
		t.Fatalf("with a protected package of the same name: %+v (%q)", files, reports)
	}
}

// TestEngineInstallFindsTheProtectedRootByItsManifest answers at once for a
// package the installation placed in a folder named otherwise than the
// catalogue name, by the manifest's name and pinned hash.
func TestEngineInstallFindsTheProtectedRootByItsManifest(t *testing.T) {
	tools, _ := newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented.cpp-vulkan", nil)
	account := withCatalogEntries(t, entry)
	staged, err := writePackageRoot(entry, archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(tools, enginePackagesDir, "invented")
	if err := os.MkdirAll(filepath.Dir(protected), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(staged, protected); err != nil {
		t.Fatal(err)
	}
	var output, diagnostics bytes.Buffer
	if err := engineInstall([]string{"invented.cpp-vulkan", "--json"}, &output, &diagnostics); err != nil {
		t.Fatalf("engine install: %v\n%s", err, diagnostics.String())
	}
	var answer installedPackageAnswer
	if err := json.Unmarshal(output.Bytes(), &answer); err != nil || answer.Folder != protected {
		t.Fatalf("answer %s (%v), want folder %s", output.String(), err, protected)
	}
	if _, err := os.Stat(account); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the account folder was written: %v", err)
	}
}

// TestAccountRootStandsUnderALaterCatalogue keeps an account root written
// under one catalogue when a later catalogue pins a newer manifest and lists
// the earlier hash; a hash neither lists is left out.
func TestAccountRootStandsUnderALaterCatalogue(t *testing.T) {
	_, declarations := newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	if _, err := writePackageRoot(entry, archive, account); err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	later := entry
	later.ManifestSHA256 = strings.Repeat("c", 64)
	later.EarlierManifestSHA256 = []string{entry.ManifestSHA256}
	engineCatalog = append(slices.DeleteFunc(slices.Clone(engineCatalog), func(e engineCatalogEntry) bool { return e.Name == "invented" }), later)
	if files := p.readPackageDeclarations(nil, nil, nil); len(files) != 1 || files[0].Declaration.Name != "invented" {
		t.Fatalf("under the later catalogue: %+v", files)
	}
	later.EarlierManifestSHA256 = nil
	engineCatalog[len(engineCatalog)-1] = later
	if files := p.readPackageDeclarations(nil, nil, nil); len(files) != 0 {
		t.Fatalf("a hash no catalogue lists stands: %+v", files)
	}
}

// TestAFailedRootReplacementKeepsTheEarlierRoot replaces an account root
// whose new copy cannot take its place: the earlier root is back in place,
// and an earlier root a run left aside with no root beside it is put back
// at the next run.
func TestAFailedRootReplacementKeepsTheEarlierRoot(t *testing.T) {
	newInstallationDir(t)
	entry, archive := providerPackageArchive(t, "invented", nil)
	account := withCatalogEntries(t, entry)
	final, err := writePackageRoot(entry, archive, account)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(final, "earlier")
	if err := os.WriteFile(marker, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An earlier version of the root: its manifest is not the pinned one, so
	// the run replaces it instead of answering with it.
	if err := os.WriteFile(filepath.Join(final, enginePackageManifest), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := renamePackageRoot
	t.Cleanup(func() { renamePackageRoot = saved })
	renamePackageRoot = func(from, to string) error {
		if strings.HasPrefix(filepath.Base(from), ".invented-") && !strings.Contains(filepath.Base(from), "-old-") {
			return errors.New("the new root cannot take its place")
		}
		return saved(from, to)
	}
	if _, err := writePackageRoot(entry, archive, account); err == nil {
		t.Fatal("the replacement reported success")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the earlier root is gone: %v", err)
	}
	renamePackageRoot = saved

	aside := filepath.Join(account, ".invented-old-0123456789abcdef")
	if err := os.Rename(final, aside); err != nil {
		t.Fatal(err)
	}
	restoreAsideRoots(account, "invented")
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the root left aside was not put back: %v", err)
	}
	if _, err := os.Stat(aside); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the aside folder stays: %v", err)
	}
}
