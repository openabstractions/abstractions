//go:build windows

package main

import (
	"encoding/json"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// TestAnInstalledPackagesOwnProviderIsNoPackageByPath reads an installed
// package root that holds oa-engine.json: its declared provider is served,
// and every other program in or near a package folder stays refused.
func TestAnInstalledPackagesOwnProviderIsNoPackageByPath(t *testing.T) {
	tools, declarations := newInstallationDir(t)
	pkg := stageInventedPackage(t, tools)
	manifest, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg.root, enginePackageManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(pkg.root, "other.exe")
	copyProgram(t, testProgram(t), other)
	foreign := filepath.Join(t.TempDir(), "foreign")
	if err := os.MkdirAll(foreign, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(foreign, enginePackageManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	stranger := filepath.Join(foreign, "invented-provider.exe")
	copyProgram(t, testProgram(t), stranger)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, _ bool) bool { return true }
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	declared := func(program, name string, args ...string) providerDeclaration {
		return providerDeclaration{Name: name, Program: identity.CanonicalProgramPath(filepath.Clean(program)), Arguments: args,
			Endpoint: name, Transport: transportNative, Activation: "on_demand"}
	}
	if p.refusesByPath(declared(pkg.program, "invented", "serve", "--endpoint", "{endpoint}")) {
		t.Fatal("the installed package's own provider is refused")
	}
	for what, d := range map[string]providerDeclaration{
		"another program in the package folder": declared(other, "invented"),
		"another provider name":                 declared(pkg.program, "someone-else"),
		"a foreign folder with a manifest":      declared(stranger, "invented"),
		"a serve-package line":                  declared(pkg.program, "invented", servePackageCommand, "--package", pkg.root),
	} {
		if !p.refusesByPath(d) {
			t.Errorf("%s is not refused", what)
		}
	}
	standingPackageImage = func(string, bool) bool { return false }
	if !p.refusesByPath(declared(pkg.program, "invented")) {
		t.Fatal("an image that fails the standing check is served")
	}
}

// TestAnInstalledRootsOwnServePackageLineServesOnlyItsRoot admits the
// serve-package line of an installed package root's own provider, with
// exactly the words its declaration.json names, and refuses every other
// serve-package line. None of those refused holds the package's memory.
func TestAnInstalledRootsOwnServePackageLineServesOnlyItsRoot(t *testing.T) {
	tools, declarations := newInstallationDir(t)
	words := []string{servePackageCommand, "--endpoint", "{endpoint}"}
	pkg := stageInventedPackage(t, tools)
	spec := registration.RegistrationSpec{Program: "invented-provider.exe", Providers: []registration.ProviderFacet{pkg.facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	spec.Providers[0].Arguments = words
	encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg.root, packageDeclarationFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg.root, enginePackageManifest), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(pkg.root, "other.exe")
	copyProgram(t, testProgram(t), other)
	outside := filepath.Join(t.TempDir(), "invented-provider.exe")
	copyProgram(t, testProgram(t), outside)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, _ bool) bool { return true }
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	declared := func(program string, args ...string) providerDeclaration {
		return providerDeclaration{Name: "invented", Program: identity.CanonicalProgramPath(filepath.Clean(program)), Arguments: args,
			Endpoint: "invented", Transport: transportNative, Activation: "on_demand"}
	}
	own := declared(pkg.program, words...)
	if p.refusesByPath(own) {
		t.Fatal("the root's own serve-package line is refused")
	}
	if held := p.enginePackageHolds(own); !slices.Equal(held, []string{resourceMemory}) {
		t.Errorf("the root's own provider holds %v, want memory", held)
	}
	for what, d := range map[string]providerDeclaration{
		"--package":          declared(pkg.program, append(slices.Clone(words), "--package", pkg.root)...),
		"--package=":         declared(pkg.program, append(slices.Clone(words), "--package="+pkg.root)...),
		"-package":           declared(pkg.program, append(slices.Clone(words), "-package", pkg.root)...),
		"a program outside":  declared(outside, words...),
		"other words":        declared(pkg.program, append(slices.Clone(words), "--idle", "1m")...),
		"an unnamed program": declared(other, words...),
	} {
		if !p.refusesByPath(d) {
			t.Errorf("%s is not refused", what)
		}
		if held := p.enginePackageHolds(d); len(held) != 0 {
			t.Errorf("%s holds %v", what, held)
		}
	}
	standingPackageImage = func(string, bool) bool { return false }
	if !p.refusesByPath(own) {
		t.Error("a changed program file is served")
	}
	if held := p.enginePackageHolds(own); len(held) != 0 {
		t.Errorf("a changed program file holds %v", held)
	}
}

// TestAnInstalledRootsOwnServeLineHoldsOnlyWithItsWords gives an installed
// package root the serve lines of the real llama.cpp and stable-diffusion.cpp
// declarations. Its own provider holds the package's memory with the words
// the declaration gives, before and after a model was hosted, when the
// runtime has written its own serve flags beside them. A line with other
// words, or with --package in any spelling, holds nothing.
func TestAnInstalledRootsOwnServeLineHoldsOnlyWithItsWords(t *testing.T) {
	for _, source := range []struct {
		adopter  string
		provider int
	}{{"llamacpp", 0}, {"sdcpp", 0}, {"sdcpp", 1}} {
		t.Run(source.adopter+"-"+strconv.Itoa(source.provider), func(t *testing.T) {
			path := privateInput(t, "..", "adopters", "llamacpp", "manifest", "declaration.json")
			if source.adopter == "sdcpp" {
				path = privateInput(t, "..", "adopters", "sdcpp", "manifest", "declaration.json")
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var real struct {
				Providers []struct {
					Arguments []string `json:"arguments"`
				} `json:"providers"`
			}
			if err := json.Unmarshal(raw, &real); err != nil {
				t.Fatal(err)
			}
			words := real.Providers[source.provider].Arguments
			tools, declarations := newInstallationDir(t)
			pkg := stageInventedPackage(t, tools)
			spec := registration.RegistrationSpec{Program: "invented-provider.exe", Providers: []registration.ProviderFacet{pkg.facet},
				Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
			spec.Providers[0].Arguments = words
			encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkg.root, packageDeclarationFile), encoded, 0o600); err != nil {
				t.Fatal(err)
			}
			manifest, err := os.ReadFile(privateInput(t, "..", "adopters", "engine-template", "manifest", "oa-engine.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(pkg.root, enginePackageManifest), manifest, 0o600); err != nil {
				t.Fatal(err)
			}
			savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
			t.Cleanup(func() {
				standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
			})
			standingInstallFolders = func() []string { return nil }
			standingUserInstallFolder = func() string { return tools }
			standingPackageImage = func(string, bool) bool { return true }
			p := &runtimeProviders{dir: t.TempDir(), installation: declarations, report: func(err error) { t.Log(err) },
				supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
			declared := func(args ...string) providerDeclaration {
				return providerDeclaration{Name: "invented", Program: pkg.program, Arguments: args,
					Endpoint: "invented", Transport: transportNative, Activation: "on_demand"}
			}
			hosted := append(slices.Clone(words), argRuntimeProgram, `C:\OA\oa.exe`, argKeyWrap, keyWrapEndpoint, argIdle, "10m",
				argEmbed, argEngineArg, "--ctx-size=8192", argModel, "qwen=models/q.gguf", argModelContent, "models/q.gguf=sha256:00")
			taken := map[string][]string{"its own words": words, "after a model was hosted": hosted}
			if source.adopter == "llamacpp" {
				// The model host lines 0.9.0 and the 0.9.1 previews wrote, after
				// the package takes them over.
				for _, record := range []string{"modelhost-waiting-0.9.0.json", "modelhost-waiting-0.9.1-23.json", "modelhost-waiting-0.9.1-24.json"} {
					taken["taken over from "+record] = takenOverArguments(t, record, words)
				}
			}
			for what, args := range taken {
				if held := p.enginePackageHolds(declared(args...)); !slices.Equal(held, []string{resourceMemory}) {
					t.Errorf("%s: holds %v, want memory", what, held)
				}
			}
			for what, args := range map[string][]string{
				"other words":     append(slices.Clone(words), "--engine-path", `C:\elsewhere`),
				"--package":       append(slices.Clone(hosted), "--package", pkg.root),
				"--package=":      append(slices.Clone(words), "--package="+pkg.root),
				"-package":        append(slices.Clone(words), "-package", pkg.root),
				"another command": append([]string{"check"}, words[1:]...),
				"--engine":        append(slices.Clone(hosted), "--engine", `C:\elsewhere\llama-server.exe`),
				"--video-engine":  append(slices.Clone(hosted), "--video-engine", `C:\elsewhere\sd-server.exe`),
				"--endpoint":      append(slices.Clone(hosted), "--endpoint", "another"),
				"--state":         append(slices.Clone(hosted), "--state", `C:\elsewhere`),
				"--resource":      append(slices.Clone(hosted), "--resource", "card:1"),
			} {
				if held := p.enginePackageHolds(declared(args...)); len(held) != 0 {
					t.Errorf("%s holds %v", what, held)
				}
			}
		})
	}
}

// takenOverArguments is the serve line a package whose own line is words
// keeps after it takes over the model host registration record names.
func takenOverArguments(t *testing.T, record string, words []string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", record))
	if err != nil {
		t.Fatal(err)
	}
	var shape struct {
		Registration registration.Registration `json:"registration"`
	}
	text := strings.NewReplacer("{tools_json}", `C:\\OA\\tools`, "{runtime_json}", `C:\\OA\\tools\\oa.exe`).Replace(string(raw))
	if err := json.Unmarshal([]byte(text), &shape); err != nil {
		t.Fatal(err)
	}
	old := shape.Registration.Spec
	next := registration.RegistrationSpec{Program: "invented-provider.exe", Providers: []registration.ProviderFacet{{Name: old.Providers[0].Name, Arguments: words}}}
	got := withPersonArguments(next, old, registration.FacetReference{Kind: registration.FacetKindProvider, Name: old.Providers[0].Name}, nil)
	return got.Providers[0].Arguments
}
