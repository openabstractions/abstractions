package main

import (
	"runtime"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// The router asks picture hosts by their installed package's build for
// this system: a build whose targets name this PC's family, then a graphics
// build, then a processor build, then a host with no package build, each
// tier by name. At one build, a host OpenAbstractions installed comes before
// another maker's package. Names carry no rank.
func TestPictureHostsRankByTheirBuild(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	goos, goarch := reviewed.PackagePlatform(runtime.GOOS, runtime.GOARCH)
	build := func(backend engine.EngineBackend, targets ...string) []engine.EngineBuild {
		return []engine.EngineBuild{{OS: goos, Arch: goarch, Backend: backend, Targets: targets},
			{OS: "elsewhere", Arch: goarch, Backend: engine.EngineBackendHip, Targets: []string{"gfx-this"}}}
	}
	roots := map[string][]engine.EngineBuild{
		"a-processor-image": build(engine.EngineBackendCPU),
		"b-graphics-image":  build(engine.EngineBackendVulkan),
		"c-family-image":    build(engine.EngineBackendHip, "gfx-other", "gfx-this"),
		"d-other-family":    build(engine.EngineBackendHip, "gfx-other"),
		"a-stranger-image":  build(engine.EngineBackendVulkan),
		"z-shipped-image":   build(engine.EngineBackendVulkan),
	}
	savedRoot, savedBuilds, savedFamilies, savedStanding := pictureBuildRoot, packageRootBuilds, machineFamilies, pictureHostStanding
	t.Cleanup(func() {
		pictureBuildRoot, packageRootBuilds, machineFamilies, pictureHostStanding = savedRoot, savedBuilds, savedFamilies, savedStanding
	})
	// Every host but the stranger's has product standing.
	pictureHostStanding = func(_ *runtimeProviders, file providerFile) bool { return file.Declaration.Name != "a-stranger-image" }
	pictureBuildRoot = func(_ *runtimeProviders, file providerFile) (string, bool) {
		_, ok := roots[file.Declaration.Name]
		return file.Declaration.Name, ok
	}
	packageRootBuilds = func(root string) []engine.EngineBuild { return roots[root] }
	machineFamilies = func() []string { return []string{"gfx-this"} }

	p := &runtimeProviders{principal: principal, report: func(err error) { t.Error(err) }, supervisors: map[string]*providerSupervisor{}, mediated: map[string]mediatedProvider{}}
	for _, name := range []string{"pytorch-image", "a-processor-image", "b-graphics-image", "c-family-image", "d-other-family", "lemonade-image", "a-stranger-image", "z-shipped-image"} {
		p.supervisors[name] = newFixtureProviderSupervisor(t, p, pictureProviderFile(program, name, "flux2-klein-4b"))
		p.supervisors[name].readiness = wire.DeclarationReadinessReady
	}
	var got []string
	for _, h := range p.nativeInferenceHosts() {
		got = append(got, h.Name)
	}
	want := []string{"c-family-image", "b-graphics-image", "d-other-family", "z-shipped-image", "a-stranger-image", "a-processor-image", "lemonade-image", "pytorch-image"}
	if !slices.Equal(got, want) {
		t.Fatalf("the router asks %v, want %v", got, want)
	}
}
