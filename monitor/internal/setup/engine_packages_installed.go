package setup

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// Services an engine package's provider declares for a modality.
const ChatService = "abstraction.inference/chat@1"

// EnginePackagesFolder is the folder of the package roots beside the
// installation's tools: <core tools>/engines.
func EnginePackagesFolder(tools string) string { return filepath.Join(tools, "engines") }

// InstalledEnginePackage is one package root under the engine packages
// folder: its folder name, its root, the program its declaration.json names
// inside the root, and the provider facets that declaration holds.
type InstalledEnginePackage struct {
	Name, Root, Program string
	Providers           []registration.ProviderFacet
}

// installedDeclarationLimit bounds one declaration.json.
const installedDeclarationLimit = 1 << 20

// InstalledEnginePackages reads every package root under folder, in name
// order. Each package is read alone: one whose root is a link, whose
// declaration.json is missing or damaged, or whose program lies outside its
// root is left out with one log line. A folder that does not exist holds no
// package.
func InstalledEnginePackages(folder string) []InstalledEnginePackage {
	entries, err := os.ReadDir(folder)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			slog.Warn("the engine packages folder {folder} cannot be read: {cause}", "component", "setup", "folder", folder, "cause", err)
		}
		return nil
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var out []InstalledEnginePackage
	for _, e := range entries {
		if pkg, ok := ReadInstalledEnginePackage(filepath.Join(folder, e.Name())); ok {
			out = append(out, pkg)
		}
	}
	return out
}

// ReadInstalledEnginePackage reads the one package root root, as
// InstalledEnginePackages reads each.
func ReadInstalledEnginePackage(root string) (InstalledEnginePackage, bool) {
	name := filepath.Base(root)
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
		if err == nil && info.Mode()&fs.ModeSymlink != 0 {
			slog.Warn("engine package {app} left out: its root is a link", "component", "setup", "app", name)
		}
		return InstalledEnginePackage{}, false
	}
	path := filepath.Join(root, "declaration.json")
	file, err := os.Open(path)
	if err != nil {
		slog.Warn("engine package {app} left out: {cause}", "component", "setup", "app", name, "cause", err)
		return InstalledEnginePackage{}, false
	}
	raw := make([]byte, installedDeclarationLimit+1)
	n, _ := file.Read(raw)
	for n < len(raw) {
		m, err := file.Read(raw[n:])
		n += m
		if err != nil || m == 0 {
			break
		}
	}
	file.Close()
	if n > installedDeclarationLimit {
		slog.Warn("engine package {app} left out: its declaration.json is larger than {installed_declaration_limit} bytes", "component", "setup", "app", name, "installed_declaration_limit", installedDeclarationLimit)
		return InstalledEnginePackage{}, false
	}
	spec, err := registration.DecodeRegistrationSpec(raw[:n])
	if err != nil || spec.Program == "" || filepath.Base(spec.Program) != spec.Program || len(spec.Providers) == 0 {
		slog.Warn("engine package {app} left out: its declaration.json names no program in its root or nothing it serves: {cause}", "component", "setup", "app", name, "cause", err)
		return InstalledEnginePackage{}, false
	}
	return InstalledEnginePackage{Name: name, Root: root, Program: filepath.Join(root, spec.Program), Providers: spec.Providers}, true
}

// ServingPackage is the first installed package whose declaration has a
// provider facet declaring service, with that facet.
func ServingPackage(packages []InstalledEnginePackage, service string) (InstalledEnginePackage, registration.ProviderFacet, bool) {
	for _, pkg := range packages {
		for _, facet := range pkg.Providers {
			if slices.Contains(facet.Services, service) {
				return pkg, facet, true
			}
		}
	}
	return InstalledEnginePackage{}, registration.ProviderFacet{}, false
}
