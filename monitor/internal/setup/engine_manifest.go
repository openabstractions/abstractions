package setup

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// enginePackageManifestPath is where the installed package of the provider
// named provider keeps its oa-engine.json: under packages beside the Panel,
// in the administrator-written tools folder its program is placed in.
var enginePackageManifestPath = func(provider string) (string, error) {
	panel, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(panel), "packages", provider, "oa-engine.json"), nil
}

// enginePackageManifest reads and decodes the installed package manifest of
// the provider named provider.
func enginePackageManifest(provider string) (*engine.EngineManifest, error) {
	path, err := enginePackageManifestPath(provider)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the %s package manifest can't be read; add the installed engine feature first: %w", provider, err)
	}
	manifest, err := engine.Decode(raw)
	if err != nil {
		return nil, fmt.Errorf("the %s package manifest at %s is invalid: %w", provider, path, err)
	}
	return manifest, nil
}

// manifestInstallFolderMax is the package's longest install folder in UTF-16
// code units, or 0 when the package states none.
func manifestInstallFolderMax(m *engine.EngineManifest) int {
	if m.Limits == nil {
		return 0
	}
	return int(m.Limits.InstallFolderMaxUtf16)
}

// manifestExtensions are the package's supported extension keys, declared for
// the profile of each inference contract the package serves.
func manifestExtensions(m *engine.EngineManifest) []fwire.DeclarationExtension {
	extensions := []fwire.DeclarationExtension{}
	for _, service := range m.Serves {
		contract, ok := strings.CutPrefix(service, "abstraction.inference/")
		if !ok {
			continue
		}
		profile, _, _ := strings.Cut(contract, "@")
		for _, key := range m.SupportedExtensions {
			extensions = append(extensions, fwire.DeclarationExtension{Profile: profile, Key: key})
		}
	}
	return extensions
}

// packageManifest is the package manifest of the engine whose provider is
// provider and whose engines.tsv id is id: the installed package's, else the
// catalog's. A package neither has is an error.
func packageManifest(provider, id string) (*engine.EngineManifest, error) {
	installed, err := enginePackageManifest(provider)
	if err == nil {
		return installed, nil
	}
	if catalog, ok := product.CatalogEnginePackage(id); ok {
		return catalog, nil
	}
	return nil, err
}

// manifestFolder is the folder named name of the package installed at root,
// as its manifest's folders name it.
func manifestFolder(m *engine.EngineManifest, root, name string) (string, error) {
	folder, ok := m.Folders[name]
	if !ok {
		return "", fmt.Errorf("the %s package names no %s folder", m.Name, name)
	}
	return filepath.Join(root, filepath.FromSlash(folder)), nil
}

// InstalledPackageFormats are the model formats the parts of the engine
// packages installed beside the Panel read, each once: the packages in its
// packages and engines folders. It is empty when no installed package states
// a format; a manifest that can't be read is skipped with a log line.
func InstalledPackageFormats() []string {
	one, err := enginePackageManifestPath("any")
	if err != nil {
		slog.Warn("installed engine packages: {cause}", "component", "setup", "cause", err)
		return nil
	}
	packages := filepath.Dir(filepath.Dir(one))
	var formats []string
	for _, folder := range []string{packages, filepath.Join(filepath.Dir(packages), "engines")} {
		entries, err := os.ReadDir(folder)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			path := filepath.Join(folder, entry.Name(), "oa-engine.json")
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			m, err := engine.Decode(raw)
			if err != nil {
				slog.Warn("the engine package manifest at {path} is invalid: {cause}", "component", "setup", "path", path, "cause", err)
				continue
			}
			for _, part := range m.Parts {
				for _, f := range part.Formats {
					if !slices.Contains(formats, f) {
						formats = append(formats, f)
					}
				}
			}
		}
	}
	return formats
}
