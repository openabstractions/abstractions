package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// Engine packages: each engine installer places one package root,
// <tools>\engines\<package>\, beside the installation's declarations folder.
// The root holds the provider program, the engine files and declaration.json,
// one to maxPackageProviders provider declarations of the one program in the
// root, in the declaration file format. The installation
// reading takes each package's declaration as an installation declaration
// whose program resolves inside its own root.
//
// A package is read alone: a damaged, too new, linked or duplicate package is
// left out with one log line and every other package stays. A package whose
// folder is gone has no declaration. A packages folder that cannot be read
// marks the reading incomplete, which withdraws nothing.
const (
	enginePackagesDir      = "engines"
	packageDeclarationFile = "declaration.json"
	// packageDeclarationLimit bounds one declaration.json.
	packageDeclarationLimit = 1 << 20
	// maxPackageProviders bounds the providers one package declares.
	maxPackageProviders = 16
)

// standingPackageImage is the image check of a package's program: in a
// folder only an administrator writes, the file's owners. In a folder the
// person's programs write, the running OpenAbstractions' own signer
// (product.SameSigner); a program of any other signer, or an unsigned one,
// waits for the person's Keep. A test replaces it.
var standingPackageImage = func(program string, protected bool) bool {
	if protected {
		return trustedpath.CheckExecutable(program, trustedpath.MachineOwners()) == nil
	}
	if standingSameSigner(program) {
		return true
	}
	why := "not signed by the running OpenAbstractions' signer"
	if ok, cause := product.SignedVerdict(program); !ok && cause != "" {
		why = cause
	}
	reportUnsignedPackage(program, why)
	return false
}

// unsignedPackages holds the program and cause each unsigned package was
// last reported with, so a read that repeats every few seconds logs a cause
// once.
var unsignedPackages sync.Map

// reportUnsignedPackage writes one line naming a package program that stays
// pending for its signature, and why identity refused it.
func reportUnsignedPackage(program, why string) {
	if previous, loaded := unsignedPackages.Swap(program, why); loaded && previous == why {
		return
	}
	slog.Warn("providers: engine package waits for the person's Keep: its program's signature does not stand",
		"package", filepath.Base(filepath.Dir(program)), "program", program, "cause", why)
}

// enginePackagesRoot is the folder holding the package roots, "" when the
// runtime reads no installation.
func (p *runtimeProviders) enginePackagesRoot() string {
	if p.installation == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p.installation), enginePackagesDir)
}

// accountEnginePackagesRoot is the account's folder of engine package roots,
// which `engine install` writes from a catalogue pin. Tests replace it.
var accountEnginePackagesRoot = func() (string, error) {
	root, err := enginePackagesRoot()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(root), accountPackagesDir), nil
}

// accountPackagesDir is the account engine folder's subfolder of package
// roots.
const accountPackagesDir = "roots"

// readPackageDeclarations reads every package root's declaration: the
// installation's engines folder, then the account's. taken are the names the
// installation's declarations folder already holds; a package of such a
// name is left out. A protected root wins over an account root of the same
// manifest package name or declaration name. An account root stands only as
// a root `engine install` wrote: its manifest is one the catalogue pins, now
// or in an earlier release, for the manifest's package name.
func (p *runtimeProviders) readPackageDeclarations(digest io.Writer, evidence *providerReadEvidence, taken []string) []providerFile {
	files := p.readPackageRoots(p.enginePackagesRoot(), digest, evidence, nil)
	if p.enginePackagesRoot() != "" {
		if account, err := accountEnginePackagesRoot(); err == nil && account != "" {
			protected := map[string]string{}
			for _, f := range files {
				if name, _, ok := rootManifest(f.PackageRoot); ok {
					protected["package:"+name] = f.PackageRoot
				}
				protected["name:"+f.Declaration.Name] = f.PackageRoot
			}
			accountFiles := p.readPackageRoots(account, digest, evidence, accountRootPinned)
			held, replaced := map[string]bool{}, map[string]bool{}
			for _, f := range accountFiles {
				name, _, _ := rootManifest(f.PackageRoot)
				var machines []string
				for _, machine := range []string{protected["package:"+name], protected["name:"+f.Declaration.Name]} {
					if machine != "" {
						machines = append(machines, machine)
					}
				}
				// The newer catalogue version stands when it is whole and its
				// program has standing; the installation's root wins a tie.
				newer := len(machines) > 0 && f.unbound == "" && standingPackageImage(f.Declaration.Program, false)
				for _, machine := range machines {
					newer = newer && catalogueRank(f.PackageRoot) > catalogueRank(machine)
				}
				switch {
				case newer:
					for _, machine := range machines {
						replaced[machine] = true
					}
				case len(machines) > 0:
					held[f.PackageRoot] = true
				}
			}
			for root := range held {
				p.reportPackage(fmt.Errorf("providers: engine package %s in the account folder left out: the installation holds its name", filepath.Base(root)))
			}
			for root := range replaced {
				p.reportPackage(fmt.Errorf("providers: engine package %s in the installation left out: the account folder holds a newer version", filepath.Base(root)))
			}
			files = slices.DeleteFunc(files, func(f providerFile) bool { return replaced[f.PackageRoot] })
			for _, f := range accountFiles {
				if !held[f.PackageRoot] {
					files = append(files, f)
				}
			}
		}
	}
	counts := map[string]int{}
	for _, f := range files {
		counts[f.Declaration.Name]++
	}
	holders := p.packageNameHolders(files, counts)
	// A package with a name another package declares, or the installation's
	// declarations hold, is left out whole. When the name resolved to one
	// package before, that package keeps it and the later one waits.
	out := map[string]bool{}
	for _, f := range files {
		name, root := f.Declaration.Name, f.PackageRoot
		held := holders[name]
		switch {
		case out[root]:
		case counts[name] > 1 && held != "" && product.SameProgram(held, f.Declaration.Program):
		case counts[name] > 1 && held != "":
			p.reportPackage(fmt.Errorf("providers: engine package %s waits: %s declares %s, which %s holds",
				filepath.Base(root), filepath.Join(root, packageDeclarationFile), name, held))
			out[root] = true
		case counts[name] > 1:
			p.reportPackage(fmt.Errorf("providers: engine package %s left out: another package declares %s", filepath.Base(root), name))
			out[root] = true
		case slices.Contains(taken, name):
			p.reportPackage(fmt.Errorf("providers: engine package %s left out: the installation's declarations hold %s", filepath.Base(root), name))
			out[root] = true
		}
	}
	return slices.DeleteFunc(files, func(f providerFile) bool { return out[f.PackageRoot] })
}

// readPackageRoots reads each package root in root. admit, when given, must
// accept a root for it to be read.
func (p *runtimeProviders) readPackageRoots(root string, digest io.Writer, evidence *providerReadEvidence, admit func(string) error) []providerFile {
	if root == "" {
		return nil
	}
	if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		if err != nil && errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		p.packageIncomplete(evidence, fmt.Errorf("providers: the engine packages folder %s cannot be read; no package is withdrawn: %v", root, describeFolder(info, err)))
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		p.packageIncomplete(evidence, fmt.Errorf("providers: the engine packages folder %s cannot be read; no package is withdrawn: %w", root, err))
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var files []providerFile
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if admit != nil {
			if err := admit(dir); err != nil {
				p.reportPackage(fmt.Errorf("providers: engine package %s in the account folder left out: %w", e.Name(), err))
				continue
			}
		}
		read := p.readPackage(dir, digest, evidence)
		if admit != nil && len(read) > 0 {
			// The registered declaration is the bytes the binding judged.
			if why := packageFilesBound(dir, read[0].observed); why != "" {
				p.reportPackage(fmt.Errorf("providers: engine package %s in the account folder waits for your Keep: %s", e.Name(), why))
				for i := range read {
					read[i].unbound = why
				}
			}
		}
		files = append(files, read...)
	}
	return files
}

// packageFilesBound reports "" when the account root dir's oa-engine.json is
// a catalogue pin and its package_files pin declaration, the declaration.json
// bytes the reading took, and the root's models.json. Otherwise it names the
// file that breaks the chain.
func packageFilesBound(dir string, declaration []byte) string {
	data, err := readLimited(filepath.Join(dir, enginePackageManifest), maxPackageFile)
	if err != nil {
		return fmt.Sprintf("its %s cannot be read: %v", enginePackageManifest, err)
	}
	m, err := engine.Decode(data)
	if err != nil {
		return fmt.Sprintf("its %s is damaged: %v", enginePackageManifest, err)
	}
	digest := sha256.Sum256(data)
	if !catalogueManifestPin(m.Name, hex.EncodeToString(digest[:])) {
		return fmt.Sprintf("its %s is no catalogue package's pin", enginePackageManifest)
	}
	if len(m.PackageFiles) == 0 {
		return fmt.Sprintf("its %s pins no package files", enginePackageManifest)
	}
	pinned := func(name string, raw []byte) string {
		sum := sha256.Sum256(raw)
		if m.PackageFiles[name] != hex.EncodeToString(sum[:]) {
			return fmt.Sprintf("its %s differs from the SHA-256 its %s pins", name, enginePackageManifest)
		}
		return ""
	}
	if why := pinned(packageDeclarationFile, declaration); why != "" {
		return why
	}
	models, err := readLimited(filepath.Join(dir, packageOffersFile), packageDeclarationLimit)
	if errors.Is(err, fs.ErrNotExist) {
		if _, listed := m.PackageFiles[packageOffersFile]; listed {
			return fmt.Sprintf("its %s is missing", packageOffersFile)
		}
		return ""
	}
	if err != nil {
		return fmt.Sprintf("its %s cannot be read: %v", packageOffersFile, err)
	}
	return pinned(packageOffersFile, models)
}

func describeFolder(info fs.FileInfo, err error) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("%s is no plain folder", info.Name())
}

// readPackage reads one package root: one declaration for each provider it
// declares. A folder gone while reading has none; one that cannot be read
// marks the reading incomplete.
func (p *runtimeProviders) readPackage(dir string, digest io.Writer, evidence *providerReadEvidence) []providerFile {
	f, ok := p.readPackageRoot(dir, digest, evidence)
	if !ok {
		return nil
	}
	return f
}

func (p *runtimeProviders) readPackageRoot(dir string, digest io.Writer, evidence *providerReadEvidence) ([]providerFile, bool) {
	name := filepath.Base(dir)
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, false
	case err != nil:
		p.packageIncomplete(evidence, fmt.Errorf("providers: engine package %s cannot be read: %w", name, err))
		return nil, false
	case info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0:
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: its root is a link", name))
		return nil, false
	case !info.IsDir():
		return nil, false
	}
	path := filepath.Join(dir, packageDeclarationFile)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		if err != nil && errors.Is(err, fs.ErrNotExist) {
			p.reportPackage(fmt.Errorf("providers: engine package %s left out: it has no %s", name, packageDeclarationFile))
			return nil, false
		}
		if err != nil {
			p.packageIncomplete(evidence, fmt.Errorf("providers: engine package %s cannot be read: %w", name, err))
		} else {
			p.reportPackage(fmt.Errorf("providers: engine package %s left out: its %s is no plain file", name, packageDeclarationFile))
		}
		return nil, false
	}
	raw, err := readLimited(path, packageDeclarationLimit)
	if err != nil {
		p.packageIncomplete(evidence, fmt.Errorf("providers: engine package %s cannot be read: %w", name, err))
		return nil, false
	}
	if digest != nil {
		//unchecked: hash.Hash.Write never returns an error
		fmt.Fprintf(digest, "%s/%s\x00%d\x00", name, packageDeclarationFile, len(raw))
		//unchecked: hash.Hash.Write never returns an error
		digest.Write(raw)
	}
	var f providerFile
	if err := json.Unmarshal(raw, &f); err != nil || f.Version == 0 {
		return p.readPackageSpec(dir, raw, digest, evidence)
	}
	if f.Version > providerFileVersion {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: its declaration version %d is newer than %d", name, f.Version, providerFileVersion))
		return nil, false
	}
	if f.Version != providerFileVersion {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: declaration version %d is not %d", name, f.Version, providerFileVersion))
		return nil, false
	}
	program, err := packageRootProgram(dir, f.Declaration.Program)
	if err != nil {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: %w", name, err))
		return nil, false
	}
	f.ShippedProgram, f.Declaration.Program = f.Declaration.Program, program
	if field := validProviderDeclaration(f.Declaration); field != "" {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: invalid %s", name, field))
		return nil, false
	}
	content, err := p.packageProgramContent(program)
	if err != nil {
		p.packageIncomplete(evidence, fmt.Errorf("providers: engine package %s cannot be read: %w", name, err))
		return nil, false
	}
	if digest != nil {
		//unchecked: hash.Hash.Write never returns an error
		fmt.Fprintf(digest, "%s/%s\x00%s\x00", name, f.ShippedProgram, content)
	}
	f.Generation = applicationV3Hash(append(slices.Clone(raw), content...))
	f.DeclaredBy, f.Source, f.PackageRoot, f.observed = oasetup.DeclaredByInstallation, declarationSourceInstallation, dir, raw
	return []providerFile{f}, true
}

// readPackageSpec reads a declaration.json in the registration spec form: one
// to maxPackageProviders provider facets of distinct names and nothing else,
// their program inside the package root.
func (p *runtimeProviders) readPackageSpec(dir string, raw []byte, digest io.Writer, evidence *providerReadEvidence) ([]providerFile, bool) {
	name := filepath.Base(dir)
	if len(raw) > maxRegistrationSpecBytes {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: its declaration is larger than %d bytes", name, maxRegistrationSpecBytes))
		return nil, false
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: damaged declaration: %w", name, err))
		return nil, false
	}
	if len(spec.Providers) < 1 || len(spec.Providers) > maxPackageProviders || len(spec.Servers)+len(spec.Remotes)+len(spec.Applications) != 0 {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: its declaration must name 1 to %d providers and nothing else", name, maxPackageProviders))
		return nil, false
	}
	names := map[string]bool{}
	for _, facet := range spec.Providers {
		if names[facet.Name] {
			p.reportPackage(fmt.Errorf("providers: engine package %s left out: it declares %s twice", name, facet.Name))
			return nil, false
		}
		names[facet.Name] = true
	}
	program, err := packageRootProgram(dir, spec.Program)
	if err != nil {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: %w", name, err))
		return nil, false
	}
	shipped := spec.Program
	spec.Program = program
	if reason := registrationSpecValid(*spec); reason != "" {
		p.reportPackage(fmt.Errorf("providers: engine package %s left out: invalid %s", name, reason))
		return nil, false
	}
	// The generation carries the program's content: a replaced program is a
	// new binding, and an equal copy is the same one.
	content, err := p.packageProgramContent(program)
	if err != nil {
		p.packageIncomplete(evidence, fmt.Errorf("providers: engine package %s cannot be read: %w", name, err))
		return nil, false
	}
	if digest != nil {
		//unchecked: hash.Hash.Write never returns an error
		fmt.Fprintf(digest, "%s/%s\x00%s\x00", name, shipped, content)
	}
	generation := applicationV3Hash(append(slices.Clone(raw), content...))
	files := make([]providerFile, 0, len(spec.Providers))
	for _, facet := range spec.Providers {
		f := providerFacetCompatibility(program, facet)
		f.Generation = generation
		f.ShippedProgram, f.DeclaredBy, f.Source, f.PackageRoot, f.observed = shipped, oasetup.DeclaredByInstallation, declarationSourceInstallation, dir, slices.Clone(raw)
		files = append(files, f)
	}
	return files, true
}

// packageProgramContent is the sha256 of program's bytes, read again only
// when the file's identity, size or modification time changed.
func (p *runtimeProviders) packageProgramContent(program string) (string, error) {
	info, err := os.Stat(program)
	if err != nil {
		return "", err
	}
	id, err := identity.FileKey(program)
	if err != nil {
		return "", err
	}
	key := fmt.Sprintf("%s\x00%s\x00%d\x00%d", program, id, info.Size(), info.ModTime().UnixNano())
	if v, ok := p.programContents.Load(key); ok {
		return v.(string), nil
	}
	file, err := os.Open(program)
	if err != nil {
		return "", err
	}
	defer file.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	content := hex.EncodeToString(sum.Sum(nil))
	p.programContents.Range(func(k, _ any) bool {
		if strings.HasPrefix(k.(string), program+"\x00") {
			p.programContents.Delete(k)
		}
		return true
	})
	p.programContents.Store(key, content)
	return content, nil
}

// packageRootProgram resolves a package declaration's program, a path relative to
// the package root that stays inside it, to a regular file that is no link.
func packageRootProgram(dir, program string) (string, error) {
	if !filepath.IsLocal(program) || filepath.Clean(program) == "." {
		return "", fmt.Errorf("program %q is no path inside the package", program)
	}
	resolved := filepath.Join(dir, program)
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", fmt.Errorf("program %s cannot be read: %w", resolved, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("program %s is no plain file", resolved)
	}
	return resolved, nil
}

func readLimited(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("larger than %d bytes", limit)
	}
	return raw, nil
}

func (p *runtimeProviders) reportPackage(err error) {
	if p.report != nil {
		p.report(err)
		return
	}
	runtimeWarning(err.Error())
}

func (p *runtimeProviders) packageIncomplete(evidence *providerReadEvidence, err error) {
	if evidence != nil {
		evidence.lowerIncomplete = true
		evidence.markIncomplete()
	}
	p.reportPackage(err)
}

// packageStanding reports that program is the program of an installed
// package that declares name, and passes the image check. A root in the
// installation's engines folder takes that folder's check: the owner's ACL
// when only an administrator writes it, else a valid signature. An account
// root is judged by its own folder, which the person's programs write: on
// Windows the running OpenAbstractions' own signer. Each read and each start
// asks again.
func (p *runtimeProviders) packageStanding(program, name string) bool {
	if program == "" || name == "" || !filepath.IsAbs(program) {
		return false
	}
	pkg, ok := p.installedPackageOf(program)
	if !ok || !p.packageDeclares(program, name) {
		return false
	}
	protected := false
	if installed := p.enginePackagesRoot(); installed != "" && product.InFolder(pkg.PackageRoot, installed) {
		protected = product.Protected(filepath.Dir(p.installation), standingInstallFolders())
	} else if pkg.unbound != "" {
		return false
	}
	return standingPackageImage(pkg.Declaration.Program, protected)
}

// imageDecidesStanding reports a declaration of a package root outside the
// protected engines folder. Its registration stands only on the observed
// image's own standing (observeRegistryImageStanding); the path check above
// alone pins nothing for it.
func (p *runtimeProviders) imageDecidesStanding(f providerFile) bool {
	if f.PackageRoot == "" {
		return false
	}
	installed := p.enginePackagesRoot()
	return installed == "" || !product.InFolder(f.PackageRoot, installed) ||
		!product.Protected(filepath.Dir(p.installation), standingInstallFolders())
}

// engineImageStanding is the installation's standing of program for the
// changed-image check.
func (p *runtimeProviders) engineImageStanding(program string) engineImageStanding {
	return engineImageStanding{installed: p.installedWithStanding(program), protectedPackage: p.protectedPackageProgram(program)}
}

// admittedPackageImage is the image of an unsigned engine package program
// that the registry admitted; admitted fails once it no longer does.
type admittedPackageImage struct {
	program, digest string
	size            int64
	admitted        func() error
}

// admittedPackageImages are the unsigned programs of engine package roots in
// the administrator-only engines folder whose current file is the image the
// registry holds for them: the first image, or the one an update continued
// with (protectedPackageImageContinuous). Any other program has none.
func (p *runtimeProviders) admittedPackageImages(ctx context.Context) []admittedPackageImage {
	if p == nil || p.registrationDirectory == nil || p.registrationDirectory() == nil {
		return nil
	}
	d := p.registrationDirectory()
	seen := map[string]bool{}
	var out []admittedPackageImage
	for _, f := range p.installedDeclarations(nil) {
		program := f.Declaration.Program
		if f.PackageRoot == "" || seen[program] || !p.protectedPackageProgram(program) {
			continue
		}
		seen[program] = true
		current := func() (string, int64, error) {
			source, _, err := d.programImage(ctx, identity.NormalizeSubjectProgram(program))
			if err != nil {
				return "", 0, err
			}
			if source == nil || source.Proof != identity.ProofUnsigned {
				return "", 0, errors.New("no unsigned image admitted")
			}
			// The file's own access list, beside its folder's, admits only
			// administrators as writers.
			if err := integrationMachineCheck(program); err != nil {
				return "", 0, err
			}
			key, err := identity.FileKey(program)
			if err != nil {
				return "", 0, err
			}
			info, err := os.Stat(program)
			if err != nil {
				return "", 0, err
			}
			digest, err := p.packageProgramContent(program)
			if err != nil {
				return "", 0, err
			}
			if key != source.FileKey || source.ImageSHA256 != "" && source.ImageSHA256 != digest {
				return "", 0, errors.New("the registry admits another image")
			}
			return digest, info.Size(), nil
		}
		digest, size, err := current()
		if err != nil {
			continue
		}
		out = append(out, admittedPackageImage{program: program, digest: digest, size: size, admitted: func() error {
			now, _, err := current()
			if err == nil && now != digest {
				err = errors.New("the image changed")
			}
			return err
		}})
	}
	return out
}

// protectedPackageProgram reports that program is the program of an
// installed engine package whose root stands in the installation's engines
// folder, and that only an administrator writes that folder. A root in the
// account's folder never is.
func (p *runtimeProviders) protectedPackageProgram(program string) bool {
	if program == "" || !filepath.IsAbs(program) {
		return false
	}
	pkg, ok := p.installedPackageOf(program)
	installed := p.enginePackagesRoot()
	if !ok || installed == "" || !product.InFolder(pkg.PackageRoot, installed) {
		return false
	}
	return product.Protected(filepath.Dir(p.installation), standingInstallFolders())
}

// installedPackageOf is the installed package declaration whose program is
// program.
func (p *runtimeProviders) installedPackageOf(program string) (providerFile, bool) {
	for _, f := range p.installedDeclarations(nil) {
		if f.PackageRoot != "" && product.SameProgram(f.Declaration.Program, program) {
			return f, true
		}
	}
	return providerFile{}, false
}

// packageDeclares reports that an installed package whose program is
// program declares name.
func (p *runtimeProviders) packageDeclares(program, name string) bool {
	for _, f := range p.installedDeclarations(nil) {
		if f.PackageRoot != "" && f.Declaration.Name == name && product.SameProgram(f.Declaration.Program, program) {
			return true
		}
	}
	return false
}

// packageDeclarer reports a declaration its own package's program declared:
// the recorded declarer is the program of the installed package whose
// declaration names the declaration's program.
func (p *runtimeProviders) packageDeclarer(f providerFile) bool {
	if f.Source == declarationSourceInstallation || f.Source == declarationSourceProduct || !filepath.IsAbs(f.DeclaredBy) {
		return false
	}
	pkg, ok := p.installedPackageOf(f.Declaration.Program)
	return ok && product.SameProgram(pkg.Declaration.Program, f.DeclaredBy) && p.packageDeclares(pkg.Declaration.Program, f.Declaration.Name)
}

// packageNamesFile records the package program each declaration name last
// resolved to alone. It sits beside the operator declaration folder, whose
// .json files are all declarations.
const packageNamesFile = "engine-package-names.json"

// packageNameHolders are the package programs that held each declaration
// name before, read from packageNamesFile once; a name files declare once
// is recorded for its program. A record that cannot be read or written
// leaves the names as this run saw them, with one log line.
func (p *runtimeProviders) packageNameHolders(files []providerFile, counts map[string]int) map[string]string {
	p.packageNamesMu.Lock()
	defer p.packageNamesMu.Unlock()
	path := ""
	if p.dir != "" {
		path = filepath.Join(filepath.Dir(filepath.Clean(p.dir)), packageNamesFile)
	}
	if p.packageNames == nil {
		p.packageNames = map[string]string{}
		if path != "" {
			if raw, err := os.ReadFile(path); err == nil {
				if err := json.Unmarshal(raw, &p.packageNames); err != nil {
					p.reportPackage(fmt.Errorf("providers: %s: %w", path, err))
					p.packageNames = map[string]string{}
				}
			} else if !errors.Is(err, fs.ErrNotExist) {
				p.reportPackage(fmt.Errorf("providers: %s: %w", path, err))
			}
		}
	}
	changed := false
	for _, f := range files {
		name := f.Declaration.Name
		if counts[name] == 1 && !product.SameProgram(p.packageNames[name], f.Declaration.Program) {
			p.packageNames[name], changed = f.Declaration.Program, true
		}
	}
	if changed && path != "" {
		if err := writeAtomically(path, p.packageNames); err != nil {
			p.reportPackage(fmt.Errorf("providers: %s: %w", path, err))
		}
	}
	return maps.Clone(p.packageNames)
}

// packageOffersFile is the offers document beside a package root's
// declaration.
const packageOffersFile = "models.json"

// packageRootOffers are the offers each admitted package root states in its
// models.json. Each offer goes to the root's first provider facet whose
// engines and modalities take it; an offer no facet takes is left out with
// one log line. Only roots in the installation's engines folder count, and
// only while an administrator alone writes that folder: the offers name
// what Download fetches. A root elsewhere declares its offers through its
// provider's DeclareOffers. A missing file gives none; an unreadable one
// gives none and writes a log line. Top-level members other than offers,
// such as notes for the package's author, are passed over.
func (p *runtimeProviders) packageRootOffers() []installedPackageOffers {
	installed := p.enginePackagesRoot()
	if installed == "" || !product.Protected(filepath.Dir(p.installation), standingInstallFolders()) {
		return nil
	}
	facets := map[string][]providerFile{}
	var roots []string
	for _, f := range p.installedDeclarations(nil) {
		if f.PackageRoot == "" || f.ProviderFacet == nil || !product.InFolder(f.PackageRoot, installed) {
			continue
		}
		if _, seen := facets[f.PackageRoot]; !seen {
			roots = append(roots, f.PackageRoot)
		}
		facets[f.PackageRoot] = append(facets[f.PackageRoot], f)
	}
	var out []installedPackageOffers
	for _, root := range roots {
		name := filepath.Base(root)
		path := filepath.Clean(filepath.Join(root, packageOffersFile))
		read, fresh, err := readPackageOffers(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			if fresh {
				p.reportPackage(fmt.Errorf("providers: engine package %s shows no offers: %w", name, err))
			}
			continue
		}
		list := read.list
		byFacet := map[string][]registration.ModelOffer{}
		for _, offer := range list {
			i := slices.IndexFunc(facets[root], func(f providerFile) bool {
				return validProviderOffers(f.ProviderFacet, append(slices.Clone(byFacet[f.Declaration.Name]), offer))
			})
			if i < 0 {
				if !fresh {
					continue
				}
				p.reportPackage(fmt.Errorf("providers: engine package %s does not offer %s: no provider of the package declares engine %s with its modalities", name, offer.Model, offer.Engine))
				continue
			}
			facet := facets[root][i].Declaration.Name
			byFacet[facet] = append(byFacet[facet], offer)
		}
		for _, f := range facets[root] {
			if offers := byFacet[f.Declaration.Name]; len(offers) != 0 {
				out = append(out, installedPackageOffers{
					file:   product.EngineOffersFile{Engine: f.Declaration.Name, Product: packageOffersProduct + f.Declaration.Name, Path: path},
					sha:    read.sha,
					offers: offers,
				})
			}
		}
	}
	return out
}

// packageOffersRead is one read of a package root's models.json: its hash
// and offers, or why it shows none, for the file's size and modification
// time.
type packageOffersRead struct {
	size int64
	mod  time.Time
	sha  string
	list []registration.ModelOffer
	err  error
}

// packageOffersReads holds the last read of each models.json by path.
var packageOffersReads sync.Map

// readOffersFile reads one models.json; tests count its calls.
var readOffersFile = readInstalledOffersFile

// readPackageOffers is the offers of the models.json at path, read again
// only when its size or modification time changed. fresh reports a new
// read, whose problems are logged once.
func readPackageOffers(path string) (packageOffersRead, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		packageOffersReads.Delete(path)
		return packageOffersRead{}, true, err
	}
	if v, ok := packageOffersReads.Load(path); ok {
		if last := v.(packageOffersRead); last.size == info.Size() && last.mod.Equal(info.ModTime()) {
			return last, false, last.err
		}
	}
	read := packageOffersRead{size: info.Size(), mod: info.ModTime()}
	raw, err := readOffersFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return read, true, err
	}
	if err == nil {
		read.sha = applicationV3Hash(raw)
		if read.list, err = decodePackageOffers(raw); err != nil {
			err = fmt.Errorf("its %s is damaged: %w", packageOffersFile, err)
		}
	}
	read.err = err
	packageOffersReads.Store(path, read)
	return read, true, err
}

// packageOffersProduct prefixes the provider name that keys a package
// root's offers in a Download plan, where an installed product's code keys
// the offers its installer records.
const packageOffersProduct = "package:"

// decodePackageOffers decodes the offers member of a models.json.
func decodePackageOffers(raw []byte) ([]registration.ModelOffer, error) {
	models, err := product.DecodePackageModels(raw)
	if err != nil {
		return nil, err
	}
	return models.Offers, nil
}
