package main

import (
	"context"
	"crypto/sha256"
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
	modelidentity "github.com/openabstractions/abstraction-model/identity"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/enginebuild"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// engineCatalogEntry is one package of OA's engine package Catalog
// (modelhost.EngineCatalogJSON).
type engineCatalogEntry struct {
	Name           string `json:"name"`
	Title          string `json:"title,omitempty"`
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
	// Root marks a package that carries its own provider: its root archive's
	// address, size and SHA-256 come from the release table, and Archive
	// names the engine bundle its pack step takes.
	Root bool `json:"root,omitempty"`
	// EarlierManifestSHA256 are the manifest hashes earlier releases pinned
	// for this package name; an account package root of one still stands.
	EarlierManifestSHA256 []string `json:"earlier_manifest_sha256,omitempty"`
	// Offers are the package's own models.json offers; each file's digest
	// pins its download.
	Offers []struct {
		Model string `json:"model"`
		Title string `json:"title"`
		Files []struct {
			Name     string `json:"name"`
			Artifact struct {
				Digest string `json:"digest"`
			} `json:"artifact"`
		} `json:"files"`
	} `json:"offers,omitempty"`
}

// title is the name a person reads for the entry: its title, else its name.
func (e engineCatalogEntry) title() string {
	if e.Title != "" {
		return e.Title
	}
	return e.Name
}

// engineCatalog is the decoded Catalog.
var engineCatalog = func() []engineCatalogEntry {
	var c struct {
		Packages []engineCatalogEntry `json:"packages"`
	}
	if err := json.Unmarshal(modelhost.EngineCatalogJSON, &c); err != nil {
		panic(fmt.Sprintf("the engine catalog: %v", err))
	}
	return c.Packages
}()

// engineFamilyTitles names each model family the Catalog's offers hold
// by the offer's title. The family is the one the router gives each offered
// file. An offer whose model name is the family's own name gives the
// family's title; otherwise the family's offers must agree on one title,
// and a family whose offers disagree has none.
func engineFamilyTitles() func(string) string {
	own, shared := map[string]string{}, map[string]string{}
	for _, entry := range engineCatalog {
		for _, offer := range entry.Offers {
			title := strings.TrimSpace(offer.Title)
			for _, file := range offer.Files {
				family := modelidentity.Family(file.Name)
				if strings.EqualFold(offer.Model, family) {
					own[family] = title
				}
				if previous, found := shared[family]; found && previous != title {
					title = ""
				}
				shared[family] = title
			}
		}
	}
	return func(family string) string {
		if title, ok := own[family]; ok {
			return title
		}
		return shared[family]
	}
}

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
	data, m, err := readArchiveManifest(ctx, entry, pkgArchive)
	if err != nil {
		return "", nil, err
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

// archiveManifest is the oa-engine.json of entry's pinned archive, read
// without writing anything.
func archiveManifest(ctx context.Context, entry engineCatalogEntry, archive string) (*engine.EngineManifest, error) {
	_, m, err := readArchiveManifest(ctx, entry, programfiles.PinnedArchive{Path: archive, Size: entry.Archive.Size, SHA256: entry.Archive.SHA256, Name: entry.Archive.Name})
	return m, err
}

// readArchiveManifest reads and checks the archive's oa-engine.json: its
// SHA-256 is the catalogue's pin, and its name, version and publisher are
// the entry's.
func readArchiveManifest(ctx context.Context, entry engineCatalogEntry, pkgArchive programfiles.PinnedArchive) ([]byte, *engine.EngineManifest, error) {
	head, err := programfiles.ReadArchiveFiles(ctx, pkgArchive, []string{enginePackageManifest}, maxPackageFile)
	if err != nil {
		return nil, nil, err
	}
	data, ok := head[enginePackageManifest]
	if !ok {
		return nil, nil, fmt.Errorf("the archive %s holds no %s", entry.Archive.Name, enginePackageManifest)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != entry.ManifestSHA256 {
		return nil, nil, fmt.Errorf("the archive's %s is not the one the Catalog names", enginePackageManifest)
	}
	m, err := modelhost.DecodeEnginePackage(data, entry.Archive.Name+"/"+enginePackageManifest)
	if err != nil {
		return nil, nil, err
	}
	if m.Name != entry.Name || m.Version != entry.Version || m.Publisher != entry.Publisher {
		return nil, nil, fmt.Errorf("the archive's package is %s %s by %s, not the Catalog's", m.Name, m.Version, m.Publisher)
	}
	return data, m, nil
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
