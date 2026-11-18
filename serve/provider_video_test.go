package main

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-inference/go"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	"github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	router "github.com/openabstractions/abstraction-router/go"
)

// A native provider that declares profile video with video@1 and a
// video:<model> entry becomes a router host the job executor selects for
// that model's video jobs (inference CONTRACT.md INF-G5); applications are
// offered no video@1 endpoint, and the model serves no other profile.
func TestVideoDeclarationRoutesVideoJobsToTheProvider(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, mediated: map[string]mediatedProvider{}}
	file := providerFile{Version: providerFileVersion, Generation: "video-generation", DeclaredBy: program,
		Declaration: providerDeclaration{Name: "modelhost", Program: program, Endpoint: "private-modelhost", Transport: transportNative,
			Contracts: []string{inference.Contract, inference.VideoContract}, Resources: []string{"profile:chat", "profile:video"},
			Models: []string{"chat:tiny:1b", "video:fastwan2.2-ti2v-5b"}, Activation: wire.ActivationAttach.String()}}
	if field := validProviderDeclaration(file.Declaration); field != "" {
		t.Fatalf("video declaration refused: %s", field)
	}
	if got := file.Declaration.mediatedInferenceProfiles(); !slices.Equal(got, []string{router.ProfileChat, router.ProfileVideo}) {
		t.Fatalf("mediated profiles %v", got)
	}
	without := file.Declaration
	without.Contracts = []string{inference.Contract}
	if field := validProviderDeclaration(without); field != "models" {
		t.Fatalf("a video-scoped model without video@1: %q", field)
	}

	p.supervisors[file.Declaration.Name] = newFixtureProviderSupervisor(t, p, file)
	p.supervisors[file.Declaration.Name].readiness = wire.DeclarationReadinessReady
	p.setMediated(map[string]mediatedProvider{file.bindingID(): {Endpoint: "oa-modelhost", Ready: true}})
	for _, c := range p.Candidates() {
		if c.Reference.Contract == inference.VideoContract {
			t.Fatalf("applications were offered video@1: %+v", c.Reference)
		}
	}

	hosts := p.nativeInferenceHosts()
	if len(hosts) != 1 || !slices.Contains(hosts[0].HostProfiles(), router.ProfileVideo) {
		t.Fatalf("native hosts %+v", hosts)
	}
	if _, ok := hosts[0].NativeTransport(); !ok {
		t.Fatal("the video host has no native transport for the job executor")
	}
	routes := router.New(hosts...)
	routes.Survey()
	if d, _ := routes.Route(router.Request{Model: "fastwan2.2-ti2v-5b", Profile: router.ProfileVideo}); d.Verdict != router.WouldLoad || d.Host != "modelhost" {
		t.Fatalf("video fastwan: %s %q (%s)", d.Verdict, d.Host, d.Why)
	}
	if d, _ := routes.Route(router.Request{Model: "fastwan2.2-ti2v-5b", Profile: router.ProfileChat}); d.Verdict != router.NoHost {
		t.Fatalf("chat fastwan: %s (%s)", d.Verdict, d.Why)
	}
}

// The PyTorch provider serving hummingbird-xt-i2v (pytorch PYTORCH-D1,
// PYTORCH-T1..T9) declares the same video route: the job executor reaches
// the model through the provider's native host, and the engine kind stays
// the provider's own.
func TestTorchVideoDeclarationRoutesHummingbirdToTheProvider(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, mediated: map[string]mediatedProvider{}}
	file := providerFile{Version: providerFileVersion, Generation: "torch-video-generation", DeclaredBy: program,
		Declaration: providerDeclaration{Name: pytorchTestName, Program: program, Endpoint: "private-pytorch", Transport: transportNative,
			Contracts: []string{inference.VideoContract}, Resources: []string{"card:0", "profile:video"},
			Models: []string{"video:hummingbird-xt-i2v"}, Activation: wire.ActivationAttach.String()}}
	if field := validProviderDeclaration(file.Declaration); field != "" {
		t.Fatalf("video declaration refused: %s", field)
	}
	p.supervisors[file.Declaration.Name] = newFixtureProviderSupervisor(t, p, file)
	p.supervisors[file.Declaration.Name].readiness = wire.DeclarationReadinessReady
	p.setMediated(map[string]mediatedProvider{file.bindingID(): {Endpoint: "oa-pytorch", Ready: true}})
	hosts := p.nativeInferenceHosts()
	if len(hosts) != 1 {
		t.Fatalf("native hosts %+v", hosts)
	}
	routes := router.New(hosts...)
	routes.Survey()
	if d, _ := routes.Route(router.Request{Model: "hummingbird-xt-i2v", Profile: router.ProfileVideo}); d.Verdict != router.WouldLoad || d.Host != pytorchTestName {
		t.Fatalf("video hummingbird: %s %q (%s)", d.Verdict, d.Host, d.Why)
	}
	if d, _ := routes.Route(router.Request{Model: "hummingbird-xt-i2v", Profile: router.ProfileImage}); d.Verdict != router.NoHost {
		t.Fatalf("image hummingbird: %s (%s)", d.Verdict, d.Why)
	}
}

// The PyTorch provider serving flux2-klein-4b beside hummingbird-xt-i2v on
// one engine (PYTORCH-T10, T11) declares image@1 for the image set and
// video@1 for the video set: each model routes to the provider for its own
// profile alone.
func TestTorchImageDeclarationRoutesFluxToTheProvider(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, mediated: map[string]mediatedProvider{}}
	file := providerFile{Version: providerFileVersion, Generation: "torch-image-generation", DeclaredBy: program,
		Declaration: providerDeclaration{Name: pytorchTestName, Program: program, Endpoint: "private-pytorch", Transport: transportNative,
			Contracts: []string{inference.VideoContract, inference.ImageContract}, Resources: []string{"card:0", "profile:video", "profile:image"},
			Models: []string{"video:hummingbird-xt-i2v", "image:flux2-klein-4b"}, Activation: wire.ActivationAttach.String()}}
	if field := validProviderDeclaration(file.Declaration); field != "" {
		t.Fatalf("image declaration refused: %s", field)
	}
	p.supervisors[file.Declaration.Name] = newFixtureProviderSupervisor(t, p, file)
	p.supervisors[file.Declaration.Name].readiness = wire.DeclarationReadinessReady
	p.setMediated(map[string]mediatedProvider{file.bindingID(): {Endpoint: "oa-pytorch", Ready: true}})
	hosts := p.nativeInferenceHosts()
	if len(hosts) != 1 || !slices.Contains(hosts[0].Profiles, router.ProfileImage) {
		t.Fatalf("native hosts %+v", hosts)
	}
	routes := router.New(hosts...)
	routes.Survey()
	if d, _ := routes.Route(router.Request{Model: "flux2-klein-4b", Profile: router.ProfileImage}); d.Verdict != router.WouldLoad || d.Host != pytorchTestName {
		t.Fatalf("image flux: %s %q (%s)", d.Verdict, d.Host, d.Why)
	}
	if d, _ := routes.Route(router.Request{Model: "hummingbird-xt-i2v", Profile: router.ProfileVideo}); d.Verdict != router.WouldLoad || d.Host != pytorchTestName {
		t.Fatalf("video hummingbird: %s %q (%s)", d.Verdict, d.Host, d.Why)
	}
	for _, wrong := range []router.Request{{Model: "flux2-klein-4b", Profile: router.ProfileVideo}, {Model: "hummingbird-xt-i2v", Profile: router.ProfileImage}} {
		if d, _ := routes.Route(wrong); d.Verdict != router.NoHost {
			t.Fatalf("%s %s: %s (%s)", wrong.Profile, wrong.Model, d.Verdict, d.Why)
		}
	}
}

// pictureProviderFile is a picture provider's declaration as Setup registers
// it: image@1 with its models scoped to profile image.
func pictureProviderFile(program, name string, models ...string) providerFile {
	scoped := make([]string, 0, len(models))
	for _, model := range models {
		scoped = append(scoped, router.ProfileImage+":"+model)
	}
	return providerFile{Version: providerFileVersion, Generation: name + "-generation", DeclaredBy: program,
		Declaration: providerDeclaration{Name: name, Program: program, Endpoint: "private-" + name, Transport: transportNative,
			Contracts: []string{inference.ImageContract}, Resources: []string{"card:0", "profile:image"},
			Models: scoped, Activation: wire.ActivationAttach.String()}}
}

// image@1 asks the picture providers that hold a model by their installed
// package's build for this system: a build naming this PC's graphics family,
// then a graphics build, then a processor build. Each provider still serves
// the models only it holds, and the order holds however the providers were
// registered. Each engine runs from its own shipped program, the product
// standing the rank needs.
func TestImageAsksPictureProvidersByTheirBuild(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program := testProgram(t)
	signedByRuntimeSigner(t, program)
	machine := installedPerMachine(t)
	// Each engine's standing comes from its package root, which this
	// fixture stands in for by its program's name.
	programs := map[string]string{"family-image": "familyd.exe", "graphics-image": "graphicsd.exe", "processor-image": "processord.exe"}
	goos, goarch := reviewed.PackagePlatform(runtime.GOOS, runtime.GOARCH)
	builds := map[string][]engine.EngineBuild{
		"family-image":    {{OS: goos, Arch: goarch, Backend: engine.EngineBackendHip, Targets: []string{"gfx-this"}}},
		"graphics-image":  {{OS: goos, Arch: goarch, Backend: engine.EngineBackendVulkan}},
		"processor-image": {{OS: goos, Arch: goarch, Backend: engine.EngineBackendCPU}},
	}
	savedShips, savedRoot, savedBuilds, savedFamilies := standingShipsProvider, pictureBuildRoot, packageRootBuilds, machineFamilies
	t.Cleanup(func() {
		standingShipsProvider, pictureBuildRoot, packageRootBuilds, machineFamilies = savedShips, savedRoot, savedBuilds, savedFamilies
	})
	standingShipsProvider = func(program, name string) bool {
		file, ok := programs[name]
		return savedShips(program, name) || ok && strings.EqualFold(filepath.Base(program), shippedFixtureProgram(file))
	}
	pictureBuildRoot = func(_ *runtimeProviders, file providerFile) (string, bool) {
		_, ok := builds[file.Declaration.Name]
		return file.Declaration.Name, ok
	}
	packageRootBuilds = func(root string) []engine.EngineBuild { return builds[root] }
	machineFamilies = func() []string { return []string{"gfx-this"} }
	shippedProgram := func(file string) string {
		t.Helper()
		path := filepath.Join(machine, shippedFixtureProgram(file))
		if err := os.WriteFile(path, []byte("MZ"), 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	shipped := func(name, file string, models ...string) providerFile {
		t.Helper()
		f := pictureProviderFile(shippedProgram(file), name, models...)
		f.Source = declarationSourceInstallation
		return f
	}
	route := func(model string, files ...providerFile) *router.Decision {
		t.Helper()
		p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}, mediated: map[string]mediatedProvider{}}
		mediated := map[string]mediatedProvider{}
		for _, file := range files {
			if field := validProviderDeclaration(file.Declaration); field != "" {
				t.Fatalf("%s declaration refused: %s", file.Declaration.Name, field)
			}
			p.supervisors[file.Declaration.Name] = newFixtureProviderSupervisor(t, p, file)
			p.supervisors[file.Declaration.Name].readiness = wire.DeclarationReadinessReady
			mediated[file.bindingID()] = mediatedProvider{Endpoint: "oa-" + file.Declaration.Name, Ready: true}
		}
		p.setMediated(mediated)
		routes := router.New(p.nativeInferenceHosts()...)
		routes.Survey()
		d, _ := routes.Route(router.Request{Model: model, Profile: router.ProfileImage})
		return d
	}
	// An unrelated provider whose name sorts before every picture provider.
	other := pictureProviderFile(program, "aaa-image", "flux2-klein-4b")
	family := shipped("family-image", programs["family-image"], "flux2-klein-4b")
	graphics := shipped("graphics-image", programs["graphics-image"], "flux2-klein-4b", "graphics-only")
	processor := shipped("processor-image", programs["processor-image"], "flux2-klein-4b", "processor-only")
	for _, c := range []struct {
		files       []providerFile
		model, want string
	}{
		{[]providerFile{graphics, processor, family, other}, "flux2-klein-4b", "family-image"},
		{[]providerFile{other, processor, graphics, family}, "flux2-klein-4b", "family-image"},
		{[]providerFile{family, graphics, processor}, "graphics-only", "graphics-image"},
		{[]providerFile{family, graphics, processor}, "processor-only", "processor-image"},
		{[]providerFile{processor, graphics, other}, "flux2-klein-4b", "graphics-image"},
		{[]providerFile{other, processor}, "flux2-klein-4b", "processor-image"},
	} {
		if d := route(c.model, c.files...); d.Verdict != router.WouldLoad || d.Host != c.want {
			var names []string
			for _, file := range c.files {
				names = append(names, file.Declaration.Name)
			}
			t.Fatalf("%s with %v: %s %q (%s), want %s", c.model, names, d.Verdict, d.Host, d.Why, c.want)
		}
	}
}
