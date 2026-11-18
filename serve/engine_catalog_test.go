package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// zipPackage packs a package folder as the release does: its files by
// relative slash path.
func zipPackage(t *testing.T, dir string) (string, int64, string) {
	t.Helper()
	archive := filepath.Join(t.TempDir(), "package.zip")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		w, err := z.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	})
	if err != nil || z.Close() != nil || f.Close() != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return archive, int64(len(data)), hex.EncodeToString(sum[:])
}

// Stage E2's admission (ruling 46.4, design 3.8): a package installs from
// the archive the Catalog pins into OA's engine folder, and the runtime
// serves its serve-package declaration from there. The same package by
// any other path, and an admitted folder whose manifest changed, stay
// packages served by path; an archive other than the Catalog's installs
// nothing.
func TestCatalogPackageInstallsAndIsAdmittedOnlyFromTheEngineFolder(t *testing.T) {
	pkg := enginePackageFixture(t, "catalog-engine", "cpu")
	manifest, err := os.ReadFile(filepath.Join(pkg, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	archive, size, digest := zipPackage(t, pkg)
	sum := sha256.Sum256(manifest)
	entry := engineCatalogEntry{Name: "catalog-engine", Version: "0.1.0", Publisher: "OpenAbstractions tests", ManifestSHA256: hex.EncodeToString(sum[:])}
	entry.Archive.Size, entry.Archive.SHA256 = size, digest
	root := t.TempDir()
	savedCatalog, savedRoot := engineCatalog, enginePackagesRoot
	engineCatalog = []engineCatalogEntry{entry}
	enginePackagesRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { engineCatalog, enginePackagesRoot = savedCatalog, savedRoot })

	wrong := entry
	wrong.Archive.SHA256 = strings.Repeat("0", 64)
	if _, err := installEnginePackage(context.Background(), wrong, archive, root); err == nil {
		t.Fatal("an archive other than the Catalog's installed")
	}
	dir, err := installEnginePackage(context.Background(), entry, archive, root)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(root, "catalog-engine", "0.1.0"); dir != want {
		t.Fatalf("installed in %s, want %s", dir, want)
	}
	declaration := func(folder string) providerDeclaration {
		return providerDeclaration{Name: "engine-catalog-engine", Program: filepath.Join(t.TempDir(), "modelhostd.exe"),
			Arguments: []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", folder}}
	}
	var providers *runtimeProviders
	if providers.refusesByPath(declaration(dir)) {
		t.Fatal("the runtime refuses the admitted package")
	}
	if !providers.refusesByPath(declaration(pkg)) {
		t.Fatal("the runtime serves the same package from its build folder")
	}
	if err := os.WriteFile(filepath.Join(dir, enginePackageManifest), append(manifest, ' '), 0o600); err != nil {
		t.Fatal(err)
	}
	if !providers.refusesByPath(declaration(dir)) {
		t.Fatal("the runtime serves an admitted folder whose manifest changed")
	}
}

// engine install without --archive: the runtime's Download service fetches
// the archive the Catalog pins, by its SHA-256 and size, and the package
// installs from that copy. A Catalog pin the origin's bytes do not match
// installs nothing.
func TestCatalogArchiveIsFetchedThroughTheDownloadService(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	pkg := enginePackageFixture(t, "catalog-engine", "cpu")
	manifest, err := os.ReadFile(filepath.Join(pkg, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	archive, size, digest := zipPackage(t, pkg)
	body, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "catalog-engine.zip", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(origin.Close)
	sum := sha256.Sum256(manifest)
	entry := engineCatalogEntry{Name: "catalog-engine", Version: "0.1.0", Publisher: "OpenAbstractions tests", ManifestSHA256: hex.EncodeToString(sum[:])}
	entry.Archive.Name, entry.Archive.URL = "catalog-engine-0.1.0.zip", origin.URL+"/catalog-engine-0.1.0.zip"
	entry.Archive.Size, entry.Archive.SHA256 = size, digest

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	machine, source, err := serviceOptions{endpoint: options.endpoint, runtimeProgram: runtimeExpectation(t).Program}.machine(io.Discard, "engine install", engineUsage)
	if err != nil {
		t.Fatal(err)
	}
	w := newWaiting(time.Minute)
	defer w.stop()
	root := t.TempDir()
	var said bytes.Buffer
	fetched, err := fetchEngineArchive(w, "engine install", source, machine, entry, root, &said)
	if err != nil {
		t.Fatalf("fetch: %v (%s)", err, said.String())
	}
	if fetched != filepath.Join(root, ".downloads", entry.Archive.Name) {
		t.Fatalf("fetched to %s", fetched)
	}
	dir, err := installEnginePackage(context.Background(), entry, fetched, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, enginePackageManifest)); err != nil {
		t.Fatalf("the fetched package is not installed: %v", err)
	}

	wrong := entry
	wrong.Version = "0.2.0"
	wrong.Archive.Name = "catalog-engine-0.2.0.zip"
	wrong.Archive.SHA256 = strings.Repeat("1", 64)
	if _, err := fetchEngineArchive(w, "engine install", source, machine, wrong, root, io.Discard); err == nil {
		t.Fatal("bytes other than the Catalog's pin were fetched")
	}
}

func TestEngineInstallLeavesCoreStagedPackagesToSetup(t *testing.T) {
	var out, diagnostics bytes.Buffer
	err := engineInstall([]string{"llama.cpp-vulkan"}, &out, &diagnostics)
	if err == nil || !strings.Contains(diagnostics.String(), `the engine Catalog has no package "llama.cpp-vulkan"`) {
		t.Fatalf("engine install llama.cpp-vulkan: %v %q", err, diagnostics.String())
	}
	if _, ok := catalogEntry("llama.cpp-vulkan", ""); !ok {
		t.Fatal("the catalogue no longer lists llama.cpp-vulkan for Setup")
	}
}
