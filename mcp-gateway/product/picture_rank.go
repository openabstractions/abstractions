package product

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/gpufamily"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// Build ranks: the order image@1 asks picture engines and Setup lists them.
// A build whose targets name this computer's graphics family comes first,
// then a graphics build, then a processor build, then an engine with no
// installed package build.
const (
	rankTargetsThisPC = iota
	rankGraphicsBuild
	rankProcessorBuild
	rankNoPackageBuild
)

// PictureBuildRank is the best rank among builds for goos and goarch: 0 for
// a build whose targets name one of families, 1 for another graphics build,
// 2 for a processor build and 3 for none.
func PictureBuildRank(builds []engine.EngineBuild, goos, goarch string, families []string) int {
	goos, goarch = modelhost.PackagePlatform(goos, goarch)
	best := rankNoPackageBuild
	for _, b := range builds {
		if b.OS != goos || b.Arch != goarch {
			continue
		}
		rank := rankGraphicsBuild
		switch {
		case slices.ContainsFunc(b.Targets, func(t string) bool { return slices.Contains(families, t) }):
			rank = rankTargetsThisPC
		case b.Backend == engine.EngineBackendCPU:
			rank = rankProcessorBuild
		}
		best = min(best, rank)
	}
	return best
}

// machineFamilies is this computer's graphics families, read once.
var machineFamilies = sync.OnceValue(func() []string {
	families, _ := gpufamily.Machine()
	return families
})

// isPictureEngine reports a provider an engine package declares serving
// pictures: an OA package's declared provider or that name without
// "-image", or the provider of an installed package that serves image@1.
func isPictureEngine(provider string) bool {
	if provider == "" || provider == ModelHost || provider == ModelHostMedia {
		return false
	}
	declared := declaredEngines()
	if declared[provider].picture || declared[provider+"-image"].picture {
		return true
	}
	return installedServesPictures(provider)
}

// installedServesPictures reports that an installed engine package whose
// declaration.json declares provider serves image@1.
func installedServesPictures(provider string) bool {
	for _, tools := range packageTitleFolders() {
		engines := filepath.Join(tools, "engines")
		entries, err := os.ReadDir(engines)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			root := filepath.Join(engines, entry.Name())
			if !entry.IsDir() || !rootDeclares(root, provider) {
				continue
			}
			if manifest, err := modelhost.ReadEnginePackage(root); err == nil && slices.Contains(manifest.Serves, imageService) {
				return true
			}
		}
	}
	return false
}

func cutImage(name string) (string, bool) {
	const suffix = "-image"
	if len(name) > len(suffix) && name[len(name)-len(suffix):] == suffix {
		return name[:len(name)-len(suffix)], true
	}
	return "", false
}

// installedPictureRank is the build rank, for this system, of the installed
// engine package whose declaration.json declares provider.
func installedPictureRank(provider string) int {
	best := rankNoPackageBuild
	for _, tools := range packageTitleFolders() {
		engines := filepath.Join(tools, "engines")
		entries, err := os.ReadDir(engines)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			root := filepath.Join(engines, entry.Name())
			if !rootDeclares(root, provider) {
				continue
			}
			manifest, err := modelhost.ReadEnginePackage(root)
			if err != nil {
				continue
			}
			best = min(best, PictureBuildRank(manifest.Builds, runtime.GOOS, runtime.GOARCH, machineFamilies()))
		}
	}
	return best
}

// rootDeclares reports that root's declaration.json declares provider.
func rootDeclares(root, provider string) bool {
	raw, err := readTitleFile(filepath.Join(root, "declaration.json"))
	if err != nil {
		return false
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(spec.Providers, func(p registration.ProviderFacet) bool { return p.Name == provider })
}
