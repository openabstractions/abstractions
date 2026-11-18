package main

import (
	"runtime"
	"sync"

	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-kit/go/gpufamily"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// machineFamilies is this PC's graphics families, read once. Tests
// replace it.
var machineFamilies = sync.OnceValue(func() []string {
	families, _ := gpufamily.Machine()
	return families
})

// packageRootBuilds are the builds an installed package root's manifest
// lists. Tests replace it.
var packageRootBuilds = func(root string) []engine.EngineBuild {
	manifest, err := reviewed.ReadEnginePackage(root)
	if err != nil {
		return nil
	}
	return manifest.Builds
}

// pictureBuildRank is the rank of the build for this system in the
// installed package whose program file's declaration names.
func (p *runtimeProviders) pictureBuildRank(file providerFile) int {
	var builds []engine.EngineBuild
	if root, ok := pictureBuildRoot(p, file); ok {
		builds = packageRootBuilds(root)
	}
	return product.PictureBuildRank(builds, runtime.GOOS, runtime.GOARCH, machineFamilies())
}

// pictureHostChosen reports a host with product standing: OpenAbstractions
// installed it. A package's manifest and name give no standing.
func (p *runtimeProviders) pictureHostChosen(file providerFile) bool {
	return pictureHostStanding(p, file)
}

// pictureHostStanding is the product standing check of a picture host. Tests
// replace it.
var pictureHostStanding = func(p *runtimeProviders, file providerFile) bool { return p.shippedProvider(file) }

// pictureBuildRoot is the root of the installed package whose program
// file's declaration names. Tests replace it.
var pictureBuildRoot = func(p *runtimeProviders, file providerFile) (string, bool) {
	if p.installation == "" {
		return "", false
	}
	pkg, ok := p.installedPackageOf(file.Declaration.Program)
	return pkg.PackageRoot, ok
}
