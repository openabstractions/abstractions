package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/host"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// engineCatalogJSON is OA's engine package Catalog: each engine package OA
// publishes, by name and version, with its publisher, the SHA-256 of its
// oa-engine.json and its archive. It travels inside the signed runtime
// program, so the release signature covers it (design 3.8, ruling 46.4).
//
//go:embed engine_catalog.json
var engineCatalogJSON []byte

// engineCatalogEntry is one package of the Catalog.
type engineCatalogEntry struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Publisher      string `json:"publisher"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Archive        struct {
		Name   string `json:"name"`
		URL    string `json:"url"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	} `json:"archive"`
	Signature string `json:"signature"`
}

// engineCatalog is the decoded Catalog.
var engineCatalog = func() []engineCatalogEntry {
	var c struct {
		Packages []engineCatalogEntry `json:"packages"`
	}
	if err := json.Unmarshal(engineCatalogJSON, &c); err != nil {
		panic(fmt.Sprintf("the engine catalog: %v", err))
	}
	return c.Packages
}()

// catalogEntry is the Catalog's package name at version, or its only
// version when version is empty.
func catalogEntry(name, version string) (engineCatalogEntry, bool) {
	var found []engineCatalogEntry
	for _, e := range engineCatalog {
		if e.Name == name && (version == "" || e.Version == version) {
			found = append(found, e)
		}
	}
	if len(found) != 1 {
		return engineCatalogEntry{}, false
	}
	return found[0], true
}

// enginePackagesRoot is the folder admitted engine packages live in:
// <data>/engines/packages, one <name>/<version> folder each.
var enginePackagesRoot = func() (string, error) {
	roots, err := layout.Resolve(layout.Current())
	if err != nil {
		return "", err
	}
	return filepath.Dir(roots.Engines("packages", "x")), nil
}

// admittedEnginePackage reports whether dir is an admitted engine package:
// the folder <name>/<version> under enginePackagesRoot whose oa-engine.json
// has the SHA-256 the Catalog pins for that name and version. Modelhost
// proves every file of the build against that manifest before it runs it,
// so the Catalog's manifest pin decides which programs may run. Anything else
// is a package served by path.
func admittedEnginePackage(dir string) bool {
	_, ok := admittedEngineEntry(dir)
	return ok
}

// engineCatalogPublisher is the publisher of OA's own engine packages. A
// Catalog package of any other publisher asks the person before it is
// declared (engine.install, ruling 46.4).
const engineCatalogPublisher = "OpenAbstractions"

// thirdPartyEngineInstall is the Catalog entry of d's admitted engine
// package when its publisher is not OpenAbstractions.
func thirdPartyEngineInstall(d providerDeclaration) (engineCatalogEntry, bool) {
	if !d.servesPackageByPath() {
		return engineCatalogEntry{}, false
	}
	entry, ok := admittedEngineEntry(d.packageFolder())
	return entry, ok && entry.Publisher != engineCatalogPublisher
}

// admittedEngineEntry is admittedEnginePackage with the Catalog entry it
// admitted.
func admittedEngineEntry(dir string) (engineCatalogEntry, bool) {
	none := engineCatalogEntry{}
	root, err := enginePackagesRoot()
	if err != nil || dir == "" || !filepath.IsAbs(dir) {
		return none, false
	}
	dir = filepath.Clean(dir)
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return none, false
	}
	name, version, ok := strings.Cut(filepath.ToSlash(rel), "/")
	if !ok || strings.Contains(version, "/") || name == ".." {
		return none, false
	}
	entry, ok := catalogEntry(name, version)
	if !ok {
		return none, false
	}
	// A link or junction on the way leads elsewhere: the folder the file
	// system resolves must be the one under the resolved root.
	realDir, err := resolvePath(dir)
	if err != nil {
		return none, false
	}
	realRoot, err := resolvePath(root)
	if err != nil || !identity.SamePathName(filepath.Clean(realDir), filepath.Join(filepath.Clean(realRoot), name, version)) {
		return none, false
	}
	data, err := os.ReadFile(filepath.Join(dir, enginePackageManifest))
	if err != nil {
		return none, false
	}
	sum := sha256.Sum256(data)
	return entry, hex.EncodeToString(sum[:]) == entry.ManifestSHA256
}

// installEnginePackage admits the Catalog's package entry from archive: the
// archive must be the Catalog's by size and SHA-256, its oa-engine.json the
// Catalog's by SHA-256, and this platform's build files the manifest's by
// size and SHA-256. Only those entries are taken from the archive. The
// package lands in <root>/<name>/<version>; an admitted copy already there
// is kept. It returns the package folder.
func installEnginePackage(ctx context.Context, entry engineCatalogEntry, archive, root string) (string, error) {
	if err := checkArchivePin(archive, entry); err != nil {
		return "", err
	}
	final := filepath.Join(root, entry.Name, entry.Version)
	if admittedAt(final, entry) {
		return final, nil
	}
	z, err := zip.OpenReader(archive)
	if err != nil {
		return "", err
	}
	defer z.Close()
	members := map[string]*zip.File{}
	for _, f := range z.File {
		members[f.Name] = f
	}
	manifestFile, ok := members[enginePackageManifest]
	if !ok {
		return "", fmt.Errorf("the archive %s holds no %s", entry.Archive.Name, enginePackageManifest)
	}
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(final), "."+entry.Version+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	if err := extractMember(manifestFile, filepath.Join(stage, enginePackageManifest), int64(1<<20)); err != nil {
		return "", err
	}
	data, err := os.ReadFile(filepath.Join(stage, enginePackageManifest))
	if err != nil {
		return "", err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != entry.ManifestSHA256 {
		return "", fmt.Errorf("the archive's %s is not the one the Catalog names", enginePackageManifest)
	}
	pkg, err := modelhost.OpenIPCPackage(stage, runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if pkg.Manifest.Name != entry.Name || pkg.Manifest.Version != entry.Version || pkg.Manifest.Publisher != entry.Publisher {
		return "", fmt.Errorf("the archive's package is %s %s by %s, not the Catalog's", pkg.Manifest.Name, pkg.Manifest.Version, pkg.Manifest.Publisher)
	}
	files := append(slices.Clone(pkg.Pin.Files), pkg.Pin.Runtime.Files...)
	build := filepath.Join(stage, pkg.BuildFolder)
	if err := os.Mkdir(build, 0o700); err != nil {
		return "", err
	}
	for _, f := range files {
		member, ok := members[path.Join(pkg.BuildFolder, f.Path)]
		if !ok {
			return "", fmt.Errorf("the archive lacks %s/%s", pkg.BuildFolder, f.Path)
		}
		if err := extractMember(member, filepath.Join(build, f.Path), f.Size); err != nil {
			return "", err
		}
	}
	if err := programfiles.Verify(ctx, pkg.Name(), build, programfiles.Manifest{Files: files}); err != nil {
		return "", fmt.Errorf("the archive's build does not match its pins: %w", err)
	}
	if err := os.RemoveAll(final); err != nil {
		return "", err
	}
	if err := os.Rename(stage, final); err != nil {
		return "", err
	}
	return final, nil
}

// admittedAt reports an admitted copy of entry already at dir.
func admittedAt(dir string, entry engineCatalogEntry) bool {
	data, err := os.ReadFile(filepath.Join(dir, enginePackageManifest))
	if err != nil {
		return false
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]) == entry.ManifestSHA256
}

// checkArchivePin compares archive with the Catalog's pin by size and
// SHA-256.
func checkArchivePin(archive string, entry engineCatalogEntry) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if n != entry.Archive.Size || hex.EncodeToString(h.Sum(nil)) != entry.Archive.SHA256 {
		return fmt.Errorf("the archive %s is not the Catalog's %s (%d bytes, SHA-256 %s)", archive, entry.Archive.Name, entry.Archive.Size, entry.Archive.SHA256)
	}
	return nil
}

// extractMember writes one regular archive member of at most limit bytes to
// to, a new file.
func extractMember(member *zip.File, to string, limit int64) error {
	if !member.Mode().IsRegular() || int64(member.UncompressedSize64) > limit {
		return fmt.Errorf("the archive member %s is not a regular file of at most %d bytes", member.Name, limit)
	}
	in, err := member.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(in, limit+1)); err != nil {
		out.Close()
		return err
	}
	return errors.Join(out.Sync(), out.Close())
}
