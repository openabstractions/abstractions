package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"

	cas "github.com/openabstractions/abstraction-cas/go"
	identity "github.com/openabstractions/abstraction-identity"
)

// Where a declaration came from. The order is its precedence, lowest first:
// an operator's declaration shadows a product's, which shadows the
// installation's.
const (
	declarationSourceInstallation = "installation"
	declarationSourceProduct      = "product"
	declarationSourceOperator     = "operator"
)

// installationDeclarationPath is the directory the installation's declaration
// files live in. Tests replace it so no test reads the owner's installation.
var installationDeclarationPath = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(filepath.Clean(exe)), oasetup.InstallationDeclarationsDir), nil
}

// disabledDeclarations is the names an operator withdrew, and the file's bytes
// so the revision changes with them.
func (p *runtimeProviders) disabledDeclarations() (map[string]bool, []byte, error) {
	raw, err := os.ReadFile(p.disabledPath)
	if errors.Is(err, os.ErrNotExist) {
		if _, statErr := os.Lstat(p.disabledPath); errors.Is(statErr, os.ErrNotExist) {
			return map[string]bool{}, nil, nil
		}
	}
	if err != nil {
		return nil, nil, err
	}
	names, err := decodeDisabledDeclarations(raw)
	return names, raw, err
}

func (p *runtimeProviders) readOfferDisabledDeclarations(ctx context.Context) (map[string]bool, error) {
	raw, err := cas.ReadLimitContext(ctx, p.disabledPath, registrationRecordFileLimit)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		if _, err := os.Lstat(p.disabledPath); errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, errOffersUnreadable
	}
	return decodeDisabledDeclarations(raw)
}

func decodeDisabledDeclarations(raw []byte) (map[string]bool, error) {
	var names []string
	if err := json.Unmarshal(raw, &names); err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(names))
	for _, name := range names {
		out[name] = true
	}
	return out, nil
}

func (p *runtimeProviders) setDisabledObserved(ctx context.Context, name string, disabled bool, base []byte, admit func() error) error {
	return p.setDisabledNamesObserved(ctx, []string{name}, disabled, base, admit)
}

func (p *runtimeProviders) setDisabledNamesObserved(ctx context.Context, names []string, disabled bool, base []byte, admit func() error) error {
	var current []string
	if len(base) > 0 {
		if err := json.Unmarshal(base, &current); err != nil {
			return err
		}
	}
	size := len(current)
	if disabled {
		for _, name := range names {
			if !slices.Contains(current, name) {
				current = append(current, name)
			}
		}
	} else {
		current = slices.DeleteFunc(current, func(name string) bool { return slices.Contains(names, name) })
	}
	if len(current) == size {
		return nil
	}
	finish := p.reserveStartupHostMutation()
	if finish == nil {
		return errHostAdoptionActive
	}
	defer finish()
	p.recordDirectHostWrite(ctx)
	sort.Strings(current)
	var value any = current
	if len(current) == 0 {
		value = nil
	}
	return providerMutator(ctx, admit)(p.disabledPath, base, value)
}

// Trusted internal callers still use the same observed-byte mutation owner.
func (p *runtimeProviders) disable(name string) error {
	_, raw, err := p.disabledDeclarations()
	if err != nil {
		return err
	}
	return p.setDisabledObserved(context.Background(), name, true, raw, nil)
}
func (p *runtimeProviders) enable(name string) error {
	_, raw, err := p.disabledDeclarations()
	if err != nil {
		return err
	}
	return p.setDisabledObserved(context.Background(), name, false, raw, nil)
}

// installedDeclarations is every valid declaration file the installation
// placed, with declared_by asserted as installation and a bare program name
// resolved against the tools directory.
func (p *runtimeProviders) installedDeclarations(digest io.Writer) []providerFile {
	files, err := p.readInstalledDeclarations(digest)
	if err != nil {
		p.report(err)
	}
	return files
}
func (p *runtimeProviders) readInstalledDeclarations(digest io.Writer) ([]providerFile, error) {
	return p.readInstalledDeclarationsObserved(digest, nil)
}

func (p *runtimeProviders) readInstalledDeclarationsObserved(digest io.Writer, evidence *providerReadEvidence) ([]providerFile, error) {
	if p.installation == "" {
		return nil, nil
	}
	files, err := p.readDeclarationDirObserved(p.installation, digest, true, evidence)
	if err != nil {
		return nil, err
	}
	files = withInstalledResidency(p.installation, files)
	for i := range files {
		files[i].DeclaredBy, files[i].Source = oasetup.DeclaredByInstallation, declarationSourceInstallation
	}
	return append(files, p.readPackageDeclarations(digest, evidence, declaredNames(files))...), nil
}

// withInstalledResidency is files with model residency's installation
// declaration added when residencyd sits in the tools directory beside
// declarationsDir and no file names residency: its state folder is the
// person's own provider state, it holds memory and card:0, and it lends to
// the shipped engines the runtime names at launch, on the endpoint the
// runtime names. A registry line named
// residency shadows it, and a person's turning residency off applies to it
// by name.
func withInstalledResidency(declarationsDir string, files []providerFile) []providerFile {
	if slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == residencyName }) {
		return files
	}
	tools := filepath.Dir(declarationsDir)
	d := residencyDeclaration(hostSettings{program: filepath.Join(tools, residencyProgram)}, nil)
	if d == nil || !identity.SamePathName(filepath.Dir(d.Program), filepath.Clean(tools)) {
		return files
	}
	// The runtime names the supervised endpoint at launch, as for every
	// installation declaration.
	if i := slices.Index(d.Arguments, argEndpoint); i >= 0 && i+1 < len(d.Arguments) {
		d.Arguments[i+1] = providerEndpointToken
	}
	return append(files, providerFile{Version: providerFileVersion, Declaration: declarationOf(*d)})
}

// resolveBundledProgram resolves a bare program name shipped in a
// declaration read from declarationsDir against the tools directory that
// directory sits beside — the directory `operatorSiblings` resolves the
// runtime's own operator programs against. A name that already carries a
// path separator, or a declaration with no program (a host or a remote
// runtime), is left unchanged and bundled reads false. A resolved name that
// names no file on disk is an error naming both the shipped name and the
// resolved path.
func resolveBundledProgram(declarationsDir string, d providerDeclaration) (resolved string, bundled bool, err error) {
	program := d.Program
	if program == "" || d.remote() || d.host() || program != filepath.Base(program) {
		return program, false, nil
	}
	resolved = filepath.Join(filepath.Dir(declarationsDir), program)
	if _, err := os.Stat(resolved); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, linkErr := os.Lstat(resolved); !errors.Is(linkErr, os.ErrNotExist) {
				return resolved, true, fmt.Errorf("%s cannot be resolved at %s", program, resolved)
			}
		}
		return resolved, true, fmt.Errorf("%s cannot be read at %s: %w", program, resolved, err)
	}
	return resolved, true, nil
}

// declaredNames is the names of a file list, for shadowing.
func declaredNames(files []providerFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.Declaration.Name)
	}
	return out
}

// shadow keeps every file of higher whose name no file of lower already has.
func shadow(higher, lower []providerFile) []providerFile {
	names := declaredNames(higher)
	for _, f := range lower {
		if !slices.Contains(names, f.Declaration.Name) {
			higher = append(higher, f)
		}
	}
	return higher
}
