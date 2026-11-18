package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// packageTitleLimit bounds the oa-engine.json read for a title.
const packageTitleLimit = 1 << 20

// packageRootOf is the engine package root holding program, "" for a program
// outside a package root under an engines folder.
func packageRootOf(program string) string {
	if program == "" || !filepath.IsAbs(program) {
		return ""
	}
	root := filepath.Dir(filepath.Clean(program))
	if !strings.EqualFold(filepath.Base(filepath.Dir(root)), enginePackagesDir) {
		return ""
	}
	return root
}

// packageManifest is the decoded oa-engine.json of the package root holding
// program, nil when it has none that decodes.
func packageManifest(program string) *engine.EngineManifest {
	root := packageRootOf(program)
	if root == "" {
		return nil
	}
	raw, err := readLimited(filepath.Join(root, enginePackageManifest), packageTitleLimit)
	if err != nil {
		return nil
	}
	m, err := engine.Decode(raw)
	if err != nil {
		runtimeWarning("engine package " + filepath.Base(root) + ": its manifest gives no title: " + err.Error())
		return nil
	}
	return m
}

// packageTitle is the name a person reads for the engine package whose root
// holds program: the manifest's title, else the first engine name its
// declaration lists. It is "" for a program outside a package root. A title
// is display data and grants nothing.
func packageTitle(program string) string {
	if m := packageManifest(program); m != nil && strings.TrimSpace(m.Title) != "" {
		return strings.TrimSpace(m.Title)
	}
	root := packageRootOf(program)
	if root == "" {
		return ""
	}
	raw, err := readLimited(filepath.Join(root, packageDeclarationFile), packageDeclarationLimit)
	if err != nil {
		return ""
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		runtimeWarning("engine package " + filepath.Base(root) + ": its declaration gives no title")
		return ""
	}
	for _, provider := range spec.Providers {
		for _, e := range provider.Engines {
			if name := strings.TrimSpace(e.Name); name != "" {
				return name
			}
		}
	}
	return ""
}

// packageListsEngine reports that the manifest of the engine package whose
// root holds program lists engineID among its engine_ids.
func packageListsEngine(program, engineID string) bool {
	m := packageManifest(program)
	return engineID != "" && m != nil && slices.Contains(m.EngineIDs, engineID)
}

// installedPackageFormats are the model formats the parts of the installed
// engine packages read, each once: the packages in the installation's
// engines folder and in the account's. A manifest that does not decode is
// skipped with a warning.
func (p *runtimeProviders) installedPackageFormats() []string {
	roots := []string{p.enginePackagesRoot()}
	if account, err := accountEnginePackagesRoot(); err == nil {
		roots = append(roots, account)
	}
	var formats []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			raw, err := readLimited(filepath.Join(root, entry.Name(), enginePackageManifest), packageTitleLimit)
			if err != nil {
				continue
			}
			m, err := engine.Decode(raw)
			if err != nil {
				runtimeWarning("engine package " + entry.Name() + ": its manifest states no formats: " + err.Error())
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
