package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/enginebuild"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

func init() { engineFiles = programfiles.NewVerifier(programfiles.Options{ACL: openACL{}}) }

func sumOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func writeArchiveFile(t *testing.T, path string, data []byte) (int64, string) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return int64(len(data)), sumOf(data)
}

// httpPackageFixture is an HTTP-served package as Lemonade's are: a
// publisher's TGZ holding the program, a library and a file its review
// excludes, and the package archive holding oa-engine.json and the build's
// tree manifest, which lists the library.
func httpPackageFixture(t *testing.T) (entry engineCatalogEntry, pkgArchive, publisher string) {
	t.Helper()
	system, arch := runtime.GOOS, runtime.GOARCH
	if system == "darwin" {
		system = "macos"
	}
	if arch == "amd64" {
		arch = "x64"
	}
	dir := t.TempDir()
	program, library, readme := []byte("program bytes\n"), []byte("library bytes\n"), []byte("readme\n")
	var tgz strings.Builder
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		data []byte
	}{{"server", program}, {"lib/engine.so", library}, {"README", readme}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o644, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(f.data); err != nil {
			t.Fatal(err)
		}
	}
	if tw.Close() != nil || gz.Close() != nil {
		t.Fatal("closing the TGZ")
	}
	publisher = filepath.Join(dir, "publisher.tar.gz")
	pubSize, pubSHA := writeArchiveFile(t, publisher, []byte(tgz.String()))
	tree, err := json.Marshal(map[string]any{"files": []any{map[string]any{"path": "lib/engine.so", "size": len(library), "sha256": sumOf(library)}}})
	if err != nil {
		t.Fatal(err)
	}
	folder := system + "-" + arch + "-cpu"
	manifest, err := json.MarshalIndent(map[string]any{
		"name": "http-engine", "version": "1", "publisher": "OpenAbstractions tests",
		"serves":  []string{"abstraction.inference/speech@1"},
		"binding": map[string]any{"kind": "http-inherited", "reason": "its host starts it and serves it over HTTP"},
		"builds": []any{map[string]any{"os": system, "arch": arch, "backend": "cpu", "program": "server",
			"files": []any{
				map[string]any{"path": "server", "size": len(program), "sha256": sumOf(program)},
				map[string]any{"path": enginebuild.TreeManifestName, "size": len(tree), "sha256": sumOf(tree)}},
			"archive":  map[string]any{"name": "publisher.tar.gz", "size": pubSize, "sha256": pubSHA, "url": "https://example.invalid/publisher.tar.gz"},
			"excluded": []string{"README"}}},
		"parts": []any{}, "engine_ids": []string{"http-engine"},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	pkgArchive = filepath.Join(dir, "package.zip")
	f, err := os.Create(pkgArchive)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	for name, data := range map[string][]byte{enginePackageManifest: manifest, folder + "/" + enginebuild.TreeManifestName: tree} {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if z.Close() != nil || f.Close() != nil {
		t.Fatal("closing the package archive")
	}
	body, err := os.ReadFile(pkgArchive)
	if err != nil {
		t.Fatal(err)
	}
	entry = engineCatalogEntry{Name: "http-engine", Version: "1", Publisher: "OpenAbstractions tests", ManifestSHA256: sumOf(manifest)}
	entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256 = "package.zip", int64(len(body)), sumOf(body)
	return entry, pkgArchive, publisher
}

// An HTTP-served package installs by property: the Catalog pins its
// manifest, the manifest pins the publisher's TGZ and every file, the tree
// manifest ships in the package, and the excluded file stays out.
func TestCatalogInstallsAnHTTPServedPackageFromItsPublisherTGZ(t *testing.T) {
	entry, pkgArchive, publisher := httpPackageFixture(t)
	root := t.TempDir()
	savedCatalog, savedRoot := engineCatalog, enginePackagesRoot
	engineCatalog = []engineCatalogEntry{entry}
	enginePackagesRoot = func() (string, error) { return root, nil }
	t.Cleanup(func() { engineCatalog, enginePackagesRoot = savedCatalog, savedRoot })
	fetched := 0
	fetch := func(a engine.PackageArchive) (string, error) {
		fetched++
		return publisher, nil
	}
	dir, installed, err := installEnginePackageFrom(context.Background(), entry, pkgArchive, root, fetch)
	if err != nil {
		t.Fatal(err)
	}
	if installed == nil || installed.Binding.Kind != engine.EngineBindingKindHTTPInherited {
		t.Fatalf("the installer returned no HTTP-served manifest: %+v", installed)
	}
	if _, admitted := admittedAt(dir, entry); fetched != 1 || !admitted {
		t.Fatalf("fetched %d publisher archives; admitted %v", fetched, admitted)
	}
	m, err := modelhost.DecodeEnginePackage([]byte(mustRead(t, filepath.Join(dir, enginePackageManifest))), "installed")
	if err != nil {
		t.Fatal(err)
	}
	b := m.Builds[0]
	build := filepath.Join(dir, enginebuildFolder(b))
	if err := enginebuild.Check(context.Background(), engineFiles, "check", build, filepath.Join(t.TempDir(), "r.files"), b); err != nil {
		t.Fatalf("the installed build does not prove against its pins: %v", err)
	}
	if _, err := os.Stat(filepath.Join(build, "README")); !os.IsNotExist(err) {
		t.Fatalf("the excluded file was installed: %v", err)
	}
	if _, err := os.Stat(publisher); !os.IsNotExist(err) {
		t.Fatalf("the fetched publisher archive stayed after the install: %v", err)
	}
	names, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		if strings.HasPrefix(n.Name(), ".manifest-") {
			t.Fatalf("the manifest was written outside its package: %s", n.Name())
		}
	}
}

// A package archive whose oa-engine.json is not the one the Catalog pins
// installs nothing.
func TestCatalogRefusesAManifestOtherThanItsPin(t *testing.T) {
	entry, pkgArchive, publisher := httpPackageFixture(t)
	entry.ManifestSHA256 = strings.Repeat("0", 64)
	root := t.TempDir()
	_, _, err := installEnginePackageFrom(context.Background(), entry, pkgArchive, root, func(engine.PackageArchive) (string, error) { return publisher, nil })
	if err == nil || !strings.Contains(err.Error(), "not the one the Catalog names") {
		t.Fatalf("installed against another manifest pin: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, entry.Name)); !os.IsNotExist(err) {
		t.Fatalf("a refused package left its folder: %v", err)
	}
}

// openACL stands in for the read-only engine folder ACL, so a test can
// change a staged file the way another program could.
type openACL struct{}

func (openACL) Restrict([]string) error                  { return nil }
func (openACL) Check(string, *programfiles.Handle) error { return nil }
