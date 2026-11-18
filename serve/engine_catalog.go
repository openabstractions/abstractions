package main

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	cas "github.com/openabstractions/abstraction-cas/go"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/enginebuild"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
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

// admittedEngineEntry is admittedEnginePackage with the Catalog entry it
// admitted.
func admittedEngineEntry(dir string) (engineCatalogEntry, bool) {
	entry, _, ok := admittedEngineManifest(dir)
	return entry, ok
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

// admittedEngineManifest is admittedEngineEntry with the manifest bytes
// whose digest matched the entry.
func admittedEngineManifest(dir string) (engineCatalogEntry, []byte, bool) {
	none := engineCatalogEntry{}
	root, err := enginePackagesRoot()
	if err != nil || dir == "" || !filepath.IsAbs(dir) {
		return none, nil, false
	}
	dir = filepath.Clean(dir)
	rel, err := filepath.Rel(root, dir)
	if err != nil {
		return none, nil, false
	}
	name, version, ok := strings.Cut(filepath.ToSlash(rel), "/")
	if !ok || strings.Contains(version, "/") || name == ".." {
		return none, nil, false
	}
	entry, ok := catalogEntry(name, version)
	if !ok {
		return none, nil, false
	}
	// A link or junction on the way leads elsewhere: the folder the file
	// system resolves must be the one under the resolved root.
	realDir, err := resolvePath(dir)
	if err != nil {
		return none, nil, false
	}
	realRoot, err := resolvePath(root)
	if err != nil || !identity.SamePathName(filepath.Clean(realDir), filepath.Join(filepath.Clean(realRoot), name, version)) {
		return none, nil, false
	}
	data, err := os.ReadFile(filepath.Join(dir, enginePackageManifest))
	if err != nil {
		return none, nil, false
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != entry.ManifestSHA256 {
		return none, nil, false
	}
	return entry, data, true
}

// engineFiles installs and proves engine package build folders. Tests give
// it a folder ACL that leaves their temporary folders removable.
var engineFiles = programfiles.NewVerifier(programfiles.Options{})

// maxPackageFile bounds a package archive file read into memory: the
// manifest, a tree manifest or an app-local runtime file.
const maxPackageFile = 32 << 20

// fetchBuildArchive fetches a build's publisher archive, pinned by the
// package's manifest, and returns its local path.
type fetchBuildArchive func(engine.PackageArchive) (string, error)

// installEnginePackage is installEnginePackageFrom for a package whose
// builds all come from its own archive.
func installEnginePackage(ctx context.Context, entry engineCatalogEntry, archive, root string) (string, error) {
	dir, _, err := installEnginePackageFrom(ctx, entry, archive, root, nil)
	return dir, err
}

// installEnginePackageFrom admits the Catalog's package entry from archive,
// whatever the package's binding. The trust chain runs from the signed
// Catalog to each file: the archive must be the Catalog's by size and
// SHA-256 and its oa-engine.json the Catalog's by SHA-256; that manifest's
// pins then decide every other file. Each of this platform's builds lands in
// <root>/<name>/<version>/<os-arch-backend> through programfiles'
// archive install, which proves it and gives it the read-only ACL:
//   - A build without a publisher's archive comes from the package archive's
//     folder of that name; the manifest and the other builds' files are
//     never read.
//   - A build with one comes from that archive, fetched by fetch and pinned
//     by the manifest, with its excluded entries left out. The package
//     archive's files in the build's folder, such as its tree manifest or
//     app-local runtime, join it and must be pinned files of the build.
//
// The manifest is written last, so a package folder whose manifest matches
// the Catalog holds proven builds; an admitted copy already there is kept.
// It returns the package folder.
func installEnginePackageFrom(ctx context.Context, entry engineCatalogEntry, archive, root string, fetch fetchBuildArchive) (string, *engine.EngineManifest, error) {
	final := filepath.Join(root, entry.Name, entry.Version)
	if data, ok := admittedAt(final, entry); ok {
		m, err := modelhost.DecodeEnginePackage(data, filepath.Join(final, enginePackageManifest))
		if err != nil {
			return "", nil, err
		}
		return final, m, nil
	}
	if !filepath.IsAbs(archive) {
		abs, err := filepath.Abs(archive)
		if err != nil {
			return "", nil, err
		}
		archive = abs
	}
	pkgArchive := programfiles.PinnedArchive{Path: archive, Size: entry.Archive.Size, SHA256: entry.Archive.SHA256, Name: entry.Archive.Name}
	head, err := programfiles.ReadArchiveFiles(ctx, pkgArchive, []string{enginePackageManifest}, maxPackageFile)
	if err != nil {
		return "", nil, err
	}
	data, ok := head[enginePackageManifest]
	if !ok {
		return "", nil, fmt.Errorf("the archive %s holds no %s", entry.Archive.Name, enginePackageManifest)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != entry.ManifestSHA256 {
		return "", nil, fmt.Errorf("the archive's %s is not the one the Catalog names", enginePackageManifest)
	}
	m, err := modelhost.DecodeEnginePackage(data, entry.Archive.Name+"/"+enginePackageManifest)
	if err != nil {
		return "", nil, err
	}
	if m.Name != entry.Name || m.Version != entry.Version || m.Publisher != entry.Publisher {
		return "", nil, fmt.Errorf("the archive's package is %s %s by %s, not the Catalog's", m.Name, m.Version, m.Publisher)
	}
	system, arch := runtime.GOOS, runtime.GOARCH
	if system == "darwin" {
		system = "macos"
	}
	if arch == "amd64" {
		arch = "x64"
	}
	var builds, others []engine.EngineBuild
	for _, b := range m.Builds {
		if b.OS == system && b.Arch == arch {
			builds = append(builds, b)
		} else {
			others = append(others, b)
		}
	}
	if len(builds) == 0 {
		return "", nil, fmt.Errorf("the engine package %s has no build for %s/%s", m.Name, runtime.GOOS, runtime.GOARCH)
	}
	records := filepath.Join(root, ".records")
	if err := os.MkdirAll(records, 0o700); err != nil {
		return "", nil, err
	}
	for _, b := range builds {
		if err := installPackageBuild(ctx, m, b, append(slices.Clone(builds), others...), pkgArchive, final, records, fetch); err != nil {
			return "", nil, fmt.Errorf("%s %s: %w", m.Name, enginebuildFolder(b), err)
		}
	}
	return final, m, writePackageManifest(final, data)
}

// enginebuildFolder is a build's folder in its package, os-arch-backend.
func enginebuildFolder(b engine.EngineBuild) string {
	return b.OS + "-" + b.Arch + "-" + b.Backend.String()
}

// buildFiles are the archive paths b pins in its folder: its files and
// its app-local runtime's.
func buildFiles(b engine.EngineBuild) []string {
	var out []string
	for _, f := range b.Files {
		out = append(out, enginebuildFolder(b)+"/"+f.Path)
	}
	if b.Runtime != nil {
		for _, f := range b.Runtime.Files {
			out = append(out, enginebuildFolder(b)+"/"+f.Path)
		}
	}
	return out
}

// installPackageBuild installs one build of m into final/<folder>.
func installPackageBuild(ctx context.Context, m *engine.EngineManifest, b engine.EngineBuild, all []engine.EngineBuild, pkgArchive programfiles.PinnedArchive, final, records string, fetch fetchBuildArchive) error {
	folder := enginebuildFolder(b)
	own, err := programfiles.ReadArchiveFiles(ctx, pkgArchive, buildFiles(b), maxPackageFile)
	if err != nil {
		return err
	}
	var tree []byte
	if data, ok := own[folder+"/"+enginebuild.TreeManifestName]; ok {
		tree = data
	}
	manifest, err := enginebuild.ManifestWithTree(b, tree)
	if err != nil {
		return err
	}
	t := programfiles.Tree{Name: m.Name + " " + folder, Root: filepath.Join(final, folder), Manifest: manifest,
		Record: filepath.Join(records, m.Name+"-"+m.Version+"-"+folder+".files")}
	in := programfiles.ArchiveInstall{Tree: t, Replace: true}
	if b.Archive == nil {
		in.Archive = pkgArchive
		in.Prefix = folder + "/"
		in.Excluded = append(in.Excluded, enginePackageManifest)
		for _, other := range all {
			if enginebuildFolder(other) != folder {
				in.ExcludedFolders = append(in.ExcludedFolders, enginebuildFolder(other))
			}
		}
	} else {
		if fetch == nil {
			return fmt.Errorf("the build installs from its publisher's archive %s, and nothing fetches it", b.Archive.Name)
		}
		path, err := fetch(*b.Archive)
		if err != nil {
			return err
		}
		in.Archive = programfiles.PinnedArchive{Path: path, Size: b.Archive.Size, SHA256: b.Archive.SHA256, Name: b.Archive.Name}
		in.Excluded = slices.Clone(b.Excluded)
		in.Extra = map[string][]byte{}
		for name, data := range own {
			in.Extra[strings.TrimPrefix(name, folder+"/")] = data
		}
	}
	if _, err := engineFiles.InstallFromArchive(ctx, in); err != nil {
		return err
	}
	if b.Archive != nil {
		dropFetchedArchive(in.Archive.Path)
	}
	return nil
}

// dropFetchedArchive deletes a build's fetched archive after the build
// installed. The installed build holds every file and the archive is needed
// only to resume a failed install, so a failed delete writes a log line and
// the install stands.
func dropFetchedArchive(path string) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		log.Printf("engine catalog: installed build kept its fetched archive %s: %v", path, err)
	}
}

// writePackageManifest writes the package's oa-engine.json into final,
// after its builds.
func writePackageManifest(final string, data []byte) error {
	return cas.ReplaceLimit(filepath.Join(final, enginePackageManifest), maxPackageFile, data)
}

// admittedAt reports an admitted copy of entry already at dir, with its
// manifest bytes.
func admittedAt(dir string, entry engineCatalogEntry) ([]byte, bool) {
	data, err := os.ReadFile(filepath.Join(dir, enginePackageManifest))
	if err != nil {
		return nil, false
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:]) == entry.ManifestSHA256
}
