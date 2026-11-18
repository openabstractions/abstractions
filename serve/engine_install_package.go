package main

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// An engine package that brings its own provider is one archive of its
// package root, as the catalogue pins it: oa-engine.json, declaration.json,
// the provider program and the files they name. `engine install` writes that
// root whole into the account's engine folder, or nothing.

// exitPackageMissing is the exit status of `engine install` when the package
// archive is neither installed, nor a local copy, nor downloadable.
const exitPackageMissing = oasetup.ExitFailed

// packageRootLimit bounds one file of a package root archive.
const packageRootLimit = 8 << 30

// installedPackageAnswer is the JSON `engine install --json` writes for a
// package that brings its own provider.
type installedPackageAnswer struct {
	Package   string   `json:"package"`
	Version   string   `json:"version"`
	Folder    string   `json:"folder"`
	Provider  string   `json:"provider"`
	Providers []string `json:"providers"`
}

// rootManifest is the name and SHA-256 of dir's oa-engine.json; ok is false
// for a root that is a link or holds no manifest that decodes.
func rootManifest(dir string) (name, sum string, ok bool) {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return "", "", false
	}
	data, err := readLimited(filepath.Join(dir, enginePackageManifest), maxPackageFile)
	if err != nil {
		return "", "", false
	}
	m, err := engine.Decode(data)
	if err != nil {
		return "", "", false
	}
	digest := sha256.Sum256(data)
	return m.Name, hex.EncodeToString(digest[:]), true
}

// pinnedManifestAt reports that dir holds entry's package at the version the
// catalogue pins now.
func pinnedManifestAt(dir string, entry engineCatalogEntry) bool {
	name, sum, ok := rootManifest(dir)
	return ok && name == entry.Name && sum == entry.ManifestSHA256
}

// earlierOrPinnedManifestAt reports that dir holds entry's package at the
// pinned manifest or one an earlier release pinned.
func earlierOrPinnedManifestAt(dir string, entry engineCatalogEntry) bool {
	name, sum, ok := rootManifest(dir)
	return ok && name == entry.Name && (sum == entry.ManifestSHA256 || slices.Contains(entry.EarlierManifestSHA256, sum))
}

// accountRootPinned admits an account package root: its manifest is the one
// the catalogue pins for the manifest's package name now or pinned in an
// earlier release.
func accountRootPinned(dir string) error {
	name, sum, ok := rootManifest(dir)
	if !ok {
		return fmt.Errorf("it holds no readable %s", enginePackageManifest)
	}
	if catalogueManifestPin(name, sum) {
		return nil
	}
	return fmt.Errorf("its manifest is no catalogue package's pin")
}

// catalogueManifestPin reports that sum is the manifest the catalogue pins
// for name now or pinned in an earlier release.
func catalogueManifestPin(name, sum string) bool {
	for _, e := range engineCatalog {
		if e.Name == name && (e.ManifestSHA256 == sum || slices.Contains(e.EarlierManifestSHA256, sum)) {
			return true
		}
	}
	return false
}

// packageRootProviders are the provider names of the declaration.json in dir.
func packageRootProviders(dir string) ([]string, error) {
	raw, err := readLimited(filepath.Join(dir, packageDeclarationFile), packageDeclarationLimit)
	if err != nil {
		return nil, err
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		return nil, err
	}
	if _, err := packageRootProgram(dir, spec.Program); err != nil {
		return nil, err
	}
	var names []string
	for _, f := range spec.Providers {
		names = append(names, f.Name)
	}
	if len(names) == 0 {
		return nil, errors.New("its declaration names no provider")
	}
	return names, nil
}

// installedPackageRoot is the package root of entry already installed, by its
// manifest's name and hash, whatever its folder is called: in the
// installation's engines folder at the pinned or an earlier pinned manifest,
// whose package installer brings the later version, or in the account's at
// the pinned manifest. The newer of the two answers; the installation's wins
// a tie.
func installedPackageRoot(entry engineCatalogEntry, protected, account string) (string, bool) {
	find := func(root string, admit func(string, engineCatalogEntry) bool) (string, int) {
		best, rank := "", -1
		if root == "" {
			return best, rank
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			return best, rank
		}
		for _, e := range entries {
			dir := filepath.Join(root, e.Name())
			if strings.HasPrefix(e.Name(), ".") || !admit(dir, entry) {
				continue
			}
			if r := catalogueRank(dir); r > rank {
				best, rank = dir, r
			}
		}
		return best, rank
	}
	machine, machineRank := find(protected, earlierOrPinnedManifestAt)
	own, ownRank := find(account, func(dir string, entry engineCatalogEntry) bool {
		return pinnedManifestAt(dir, entry) && accountRootBound(dir)
	})
	switch {
	case own != "" && ownRank > machineRank && (machine == "" || accountRootStands(own)):
		return own, true
	case machine != "":
		return machine, true
	}
	return "", false
}

// accountRootBound reports that the account root dir is whole: its
// manifest pins its declaration.json and models.json bytes.
func accountRootBound(dir string) bool {
	raw, err := readLimited(filepath.Join(dir, packageDeclarationFile), packageDeclarationLimit)
	return err == nil && packageFilesBound(dir, raw) == ""
}

// accountRootStands reports that the account root dir is whole and its
// provider program has standing of its own.
func accountRootStands(dir string) bool {
	raw, err := readLimited(filepath.Join(dir, packageDeclarationFile), packageDeclarationLimit)
	if err != nil || packageFilesBound(dir, raw) != "" {
		return false
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		return false
	}
	program, err := packageRootProgram(dir, spec.Program)
	return err == nil && standingPackageImage(program, false)
}

// archiveBringsProvider reports that the pinned archive is a package root:
// it holds a declaration.json at its top.
func archiveBringsProvider(ctx context.Context, entry engineCatalogEntry, archive string) bool {
	pinned := programfiles.PinnedArchive{Path: archive, Size: entry.Archive.Size, SHA256: entry.Archive.SHA256, Name: entry.Archive.Name}
	files, err := programfiles.ReadArchiveFiles(ctx, pinned, []string{packageDeclarationFile}, packageDeclarationLimit)
	_, ok := files[packageDeclarationFile]
	return err == nil && ok
}

// localPackageCopy is a file named as entry's archive whose size and SHA-256
// match the pin, among dirs, or "".
func localPackageCopy(entry engineCatalogEntry, dirs []string) string {
	name := entry.Archive.Name
	if name == "" || filepath.Base(name) != name {
		return ""
	}
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, name)
		if archiveMatchesPin(path, entry) {
			return path
		}
	}
	return ""
}

// fileDigest is the size and SHA-256 of the regular file at path.
func fileDigest(path string) (int64, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, "", err
	}
	if !info.Mode().IsRegular() {
		return 0, "", fmt.Errorf("%s is no plain file", path)
	}
	h := sha256.New()
	n, err := io.Copy(h, file)
	if err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func archiveMatchesPin(path string, entry engineCatalogEntry) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != entry.Archive.Size {
		return false
	}
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == strings.ToLower(entry.Archive.SHA256)
}

// writePackageRoot unpacks the pinned archive into account\<name> whole: into
// a staging folder beside it, checked, then renamed into place. A failure
// leaves no root.
func writePackageRoot(entry engineCatalogEntry, archive, account string) (string, error) {
	if !archiveMatchesPin(archive, entry) {
		return "", fmt.Errorf("%s is not the archive the catalogue pins", archive)
	}
	if err := os.MkdirAll(account, 0o700); err != nil {
		return "", err
	}
	restoreAsideRoots(account, entry.Name)
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	staging := filepath.Join(account, "."+entry.Name+"-"+hex.EncodeToString(token[:]))
	if err := os.Mkdir(staging, 0o700); err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			//unchecked: a staging folder left behind holds no root and is never read
			os.RemoveAll(staging)
		}
	}()
	if err := unpackPackageArchive(archive, staging); err != nil {
		return "", err
	}
	if !pinnedManifestAt(staging, entry) {
		return "", fmt.Errorf("the archive's %s is not the one the catalogue pins", enginePackageManifest)
	}
	if _, err := packageRootProviders(staging); err != nil {
		return "", fmt.Errorf("the archive's %s: %w", packageDeclarationFile, err)
	}
	final := filepath.Join(account, entry.Name)
	// Another run that placed the same pinned root first has done the work.
	standing := func() bool { return pinnedManifestAt(final, entry) && accountRootBound(final) }
	if standing() {
		return final, nil
	}
	old := ""
	if _, err := os.Lstat(final); err == nil {
		// An older version of the root makes way for the new one and comes
		// back when the new one cannot take its place.
		old = filepath.Join(account, "."+entry.Name+"-old-"+hex.EncodeToString(token[:]))
		if err := renamePackageRoot(final, old); err != nil {
			if standing() {
				return final, nil
			}
			return "", err
		}
	}
	if err := renamePackageRoot(staging, final); err != nil {
		if standing() {
			if old != "" {
				//unchecked: the replaced root is no longer read once the new one stands
				os.RemoveAll(old)
			}
			return final, nil
		}
		if old != "" {
			if back := renamePackageRoot(old, final); back != nil {
				if standing() {
					return final, nil
				}
				return "", errors.Join(err, fmt.Errorf("the earlier root stays at %s: %w", old, back))
			}
		}
		return "", err
	}
	keep = true
	if old != "" {
		//unchecked: the replaced root is no longer read once the new one stands
		os.RemoveAll(old)
	}
	return final, nil
}

// renamePackageRoot moves a package root folder. A test replaces it.
var renamePackageRoot = os.Rename

// restoreAsideRoots puts back an earlier root that a run moved aside and
// left with no root in its place, and removes one whose place holds a root.
func restoreAsideRoots(account, name string) {
	aside, err := filepath.Glob(filepath.Join(account, "."+name+"-old-*"))
	if err != nil {
		return
	}
	final := filepath.Join(account, name)
	for _, dir := range aside {
		if _, err := os.Lstat(final); errors.Is(err, fs.ErrNotExist) {
			if err := renamePackageRoot(dir, final); err != nil {
				runtimeWarning(fmt.Sprintf("engine install: the earlier root %s cannot be put back: %v", dir, err))
			}
			continue
		}
		//unchecked: an aside copy beside a standing root is never read
		os.RemoveAll(dir)
	}
}

// unpackPackageArchive writes every file of the ZIP archive below dir. A name
// that leaves dir, a link or a file above the bound refuses the archive.
func unpackPackageArchive(archive, dir string) error {
	r, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		name := filepath.FromSlash(f.Name)
		if !filepath.IsLocal(name) {
			return fmt.Errorf("the archive entry %q leaves the package root", f.Name)
		}
		target := filepath.Join(dir, name)
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			continue
		}
		if !f.Mode().IsRegular() || f.UncompressedSize64 > packageRootLimit {
			return fmt.Errorf("the archive entry %q is no plain file within the bound", f.Name)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := writeArchiveEntry(f, target); err != nil {
			return err
		}
	}
	return nil
}

func writeArchiveEntry(f *zip.File, target string) error {
	in, err := f.Open()
	if err != nil {
		return err
	}
	defer in.Close()
	// An entry the archive marks executable, a provider program on Linux or
	// macOS, stays runnable by its owner.
	mode := os.FileMode(0o600)
	if f.Mode()&0o111 != 0 {
		mode = 0o700
	}
	out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, io.LimitReader(in, packageRootLimit+1))
	return errors.Join(err, out.Close())
}

// installedPackageProvider reports d as the provider an installed package
// root's declaration names: its program, resolved with no link on the way,
// is that declaration's program for d's name, and the image passes the
// standing check, asked again at each call.
func (p *runtimeProviders) installedPackageProvider(d providerDeclaration) bool {
	if d.remote() || d.host() || d.Program == "" || !filepath.IsAbs(d.Program) {
		return false
	}
	real, err := resolvePath(d.Program)
	if err != nil || !identity.SamePathName(filepath.Clean(real), filepath.Clean(d.Program)) {
		return false
	}
	return p.packageStanding(d.Program, d.Name)
}
