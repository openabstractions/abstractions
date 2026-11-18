package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	routerclient "github.com/openabstractions/abstraction-router/go/abstraction/router"
)

// The person's process runs a package's program to check engine words only
// for an enabled, verified registration whose image is the standing one,
// and never from an elevated process.
func TestPackageDeclareRunsOnlyForAStandingEnabledPackage(t *testing.T) {
	savedImage, savedElevated := standingPackageImage, installElevated
	t.Cleanup(func() { standingPackageImage, installElevated = savedImage, savedElevated })
	standing, elevated := true, false
	standingPackageImage = func(string, bool) bool { return standing }
	installElevated = func() bool { return elevated }
	good := registration.Registration{Spec: registration.RegistrationSpec{Program: "p.exe"}, State: registration.StateEnabled, Verification: registration.VerificationVerified}
	if !packageDeclareRuns(good) {
		t.Fatal("a standing enabled verified package is not run")
	}
	for name, change := range map[string]func(*registration.Registration){
		"disabled":   func(r *registration.Registration) { r.State = registration.StateDisabled },
		"pending":    func(r *registration.Registration) { r.State = registration.StatePendingApproval },
		"unverified": func(r *registration.Registration) { r.Verification = registration.VerificationUnverified },
		"changed":    func(r *registration.Registration) { r.Verification = registration.VerificationChanged },
	} {
		r := good
		change(&r)
		if packageDeclareRuns(r) {
			t.Fatalf("a %s registration runs", name)
		}
	}
	standing = false
	if packageDeclareRuns(good) {
		t.Fatal("an image that is not the standing one runs")
	}
	standing, elevated = true, true
	if packageDeclareRuns(good) {
		t.Fatal("an elevated process runs the package's program")
	}
}

// A package's refusal reaches the person as at most 1024 bytes of text with
// no control characters, read from at most 64 KiB of the program's output.
func TestPackageRefusalTextIsBoundedAndPlain(t *testing.T) {
	var out packageDeclareOutput
	line := []byte(packageDeclareRefusal + "--engine-arg: \x1b[31mno\x07 such\r word " + strings.Repeat("é", 2000) + "\n")
	for range 100 {
		if n, err := out.Write(line); n != len(line) || err != nil {
			t.Fatalf("write: %d %v", n, err)
		}
	}
	if len(out.b) != packageDeclareOutputLimit {
		t.Fatalf("kept %d bytes", len(out.b))
	}
	reason, ok := strings.CutPrefix(strings.SplitN(out.String(), "\n", 2)[0], packageDeclareRefusal)
	if !ok {
		t.Fatal("no refusal line")
	}
	got := plainPackageReason(reason)
	if len(got) > packageReasonLimit || !utf8.ValidString(got) || strings.ContainsFunc(got, unicode.IsControl) ||
		!strings.HasPrefix(got, "--engine-arg: [31mno such word é") {
		t.Fatalf("reason %d bytes: %q", len(got), got[:min(len(got), 80)])
	}
}

// The person's engine words replace only the words the person gave before:
// the package's own words stay, on a package's line and on the line a
// 0.9.0 model host registration carries after the takeover.
func TestPersonEngineWordsKeepThePackagesOwnWords(t *testing.T) {
	root := t.TempDir()
	program := filepath.Join(root, "bin", "provider.exe")
	if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(program, []byte("MZ"), 0o600); err != nil {
		t.Fatal(err)
	}
	declared := []string{"serve", "--endpoint", "{endpoint}", "--engine-arg", "--no-mmap", "--engine-arg=--flash-attn"}
	spec := registration.RegistrationSpec{Program: filepath.Join("bin", "provider.exe"), Providers: []registration.ProviderFacet{{Name: "pkg",
		Arguments: declared, Endpoint: "pkg", Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{},
		Activation: registration.ActivationOnDemand, Resources: []string{}, Models: []registration.ScopedModel{},
		RequiredExtensions: []registration.RequiredExtension{}, Engines: []registration.EngineFact{{ID: "e", Name: "E"}}, Recipes: []registration.ModelRecipe{}}},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), registration.EncodeRegistrationSpec(&spec), 0o600); err != nil {
		t.Fatal(err)
	}
	defaults := packageDeclaredArguments(program, "pkg")
	if !slices.Equal(defaults, declared) {
		t.Fatalf("declared arguments %q", defaults)
	}
	if got := packageDeclaredArguments(program, "other"); got != nil {
		t.Fatalf("another facet's arguments %q", got)
	}

	// A package's line with the person's earlier context.
	line := append(slices.Clone(declared), "--engine-arg=--ctx-size", "--engine-arg=32768")
	want := append(slices.Clone(declared), "--engine-arg=--ctx-size", "--engine-arg=8192")
	if got := withEngineArgs(line, defaults, []string{"--ctx-size", "8192"}); !slices.Equal(got, want) {
		t.Fatalf("package line %q, want %q", got, want)
	}
	// The takeover line of a 0.9.0 registration: the package's words, then
	// the old model host line's words, the person's.
	old := append(slices.Clone(declared), "--idle", "10m", "--engine-arg", "--mlock", "--model", "m=s/o")
	want = append(slices.Clone(declared), "--idle", "10m", "--model", "m=s/o", "--engine-arg=--ctx-size", "--engine-arg=8192")
	if got := withEngineArgs(old, defaults, []string{"--ctx-size", "8192"}); !slices.Equal(got, want) {
		t.Fatalf("0.9.0 line %q, want %q", got, want)
	}
	// No declaration found: every word is the person's, as before.
	if got := withEngineArgs(line, nil, []string{"-t"}); !slices.Equal(got, []string{"serve", "--endpoint", "{endpoint}", "--engine-arg=-t"}) {
		t.Fatalf("line without a declaration %q", got)
	}
}

// A name that is an object's id finds that object before any display name;
// a display name two objects carry is refused with both ids.
func TestCatalogueLookupTakesTheExactIdFirst(t *testing.T) {
	families := []routerclient.Family{
		{Family: "a", Objects: []routerclient.ModelObject{{Store: "s", Object: "id-1", Name: "qwen"}, {Store: "s", Object: "qwen", Name: "other"}}},
		{Family: "b", Objects: []routerclient.ModelObject{{Store: "s", Object: "id-2", Name: "qwen"}, {Store: "s", Object: "id-3", Name: "gemma"}}},
	}
	if _, object, _, ok, err := catalogueObjectNamed(families, "s", "qwen"); !ok || err != nil || object != "qwen" {
		t.Fatalf("exact id: %q %v %v", object, ok, err)
	}
	if _, object, _, ok, err := catalogueObjectNamed(families, "s", "gemma"); !ok || err != nil || object != "id-3" {
		t.Fatalf("one display name: %q %v %v", object, ok, err)
	}
	families[0].Objects = families[0].Objects[:1]
	_, _, _, ok, err := catalogueObjectNamed(families, "s", "qwen")
	if ok || !errors.Is(err, errAmbiguousObject) || !strings.Contains(err.Error(), "id-1") || !strings.Contains(err.Error(), "id-2") {
		t.Fatalf("two objects named qwen: %v %v", ok, err)
	}
}

// The models help names no --engine: the installed engine package starts its
// own engine.
func TestModelsHelpNamesNoEnginePath(t *testing.T) {
	for _, field := range strings.Fields(modelsUsage) {
		if strings.Trim(field, "[]()|,") == "--engine" {
			t.Fatalf("the help names --engine:\n%s", modelsUsage)
		}
	}
}

// rights grant --for downloads takes the registered download sources, which
// on this build are the ones it named before.
func TestDownloadsGrantTakesTheRegisteredSources(t *testing.T) {
	if got := downloadRegistryNames(); !slices.Equal(got, []string{"hf", "ollama"}) {
		t.Fatalf("registered download sources %q", got)
	}
}
