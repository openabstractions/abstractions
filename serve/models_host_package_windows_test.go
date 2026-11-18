//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

// inventedPackage is an installed engine package of an engine no Go code in
// the core names: one provider facet serving chat with one EngineFact.
type inventedPackage struct {
	root, program string
	facet         registration.ProviderFacet
}

func stageInventedPackage(t *testing.T, tools string) inventedPackage {
	t.Helper()
	root := filepath.Join(tools, enginePackagesDir, "invented")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(root, "invented-provider.exe")
	copyProgram(t, testProgram(t), program)
	facet := registration.ProviderFacet{Name: "invented", Arguments: []string{"serve", "--endpoint", "{endpoint}"}, Endpoint: "invented",
		Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
		Resources: []string{}, Models: []registration.ScopedModel{}, RequiredExtensions: []registration.RequiredExtension{},
		Engines: []registration.EngineFact{{ID: "invented-engine", Name: "Invented Engine"}}, Recipes: []registration.ModelRecipe{}}
	spec := registration.RegistrationSpec{Program: "invented-provider.exe", Providers: []registration.ProviderFacet{facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	encoded, err := registrationEncoded(registration.EncodeRegistrationSpec, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	writeGGUFPartManifest(t, root)
	return inventedPackage{root: root, program: identity.CanonicalProgramPath(filepath.Clean(program)), facet: facet}
}

// installInventedPackage stages the package with product standing and starts
// a runtime that registers it.
func installInventedPackage(t *testing.T) (inventedPackage, runtimeFlags) {
	t.Helper()
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	pkg := stageInventedPackage(t, tools)
	// The package root lies in the person's own folder: it registers on its
	// observed image, held here as ours.
	imageIsOurs(t, true)
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, pkg.program) }
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	awaitProviderState(t, options.endpoint, "invented", "the invented package", func(_ fwire.DeclarationState, listed bool) (bool, string) {
		return listed, ""
	})
	return pkg, options
}

// inventedFacet is the invented package's facet as the registry holds it.
func inventedFacet(t *testing.T, endpoint string, program string) registration.ProviderFacet {
	t.Helper()
	w := newWaiting(30 * time.Second)
	defer w.stop()
	call, done := w.call()
	defer done()
	registry, err := client.New(endpoint).ResolveRegistryV3(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	records, err := readAllRegistrations(call, registryV3Editor{registry})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if identity.SamePathName(r.Spec.Program, program) && len(r.Spec.Providers) == 1 {
			return r.Spec.Providers[0]
		}
	}
	t.Fatalf("no registration of %s among %d", program, len(records))
	return registration.ProviderFacet{}
}

// TestModelsHostRecordsRecipeForAnyPackage hosts a model whose name, store
// and object hold =, /, braces and spaces in an engine package no core code
// names. The registry holds one model and one recipe with those bytes, the
// package's arguments stay, and unhost removes both.
func TestModelsHostRecordsRecipeForAnyPackage(t *testing.T) {
	pkg, options := installInventedPackage(t)
	const name, store, object = "a=b/{c} d", "s=1", "x/y=z {w}.gguf"
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	var output, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", append(append([]string{"--as", name}, endpoint...), store+"/"+object), &output, &diagnostics); err != nil {
		t.Fatalf("models host: %v\n%s", err, diagnostics.String())
	}
	got := inventedFacet(t, options.endpoint, pkg.program)
	want := registration.ModelRecipe{Model: name, Engine: "invented-engine", Modalities: []string{"chat"},
		Objects: []registration.RecipeObject{{Role: "weights", Store: store, Object: object}}}
	if len(got.Recipes) != 1 || got.Recipes[0].Model != want.Model || got.Recipes[0].Engine != want.Engine ||
		!slices.Equal(got.Recipes[0].Modalities, want.Modalities) || !slices.Equal(got.Recipes[0].Objects, want.Objects) {
		t.Fatalf("recipes after models host: %+v", got.Recipes)
	}
	if !slices.Equal(got.Models, []registration.ScopedModel{{Modality: "chat", Model: name}}) {
		t.Fatalf("models after models host: %+v", got.Models)
	}
	if !slices.Equal(got.Arguments, pkg.facet.Arguments) {
		t.Fatalf("models host changed the package's arguments: %q", got.Arguments)
	}

	var hosts bytes.Buffer
	if err := modelsHostCommand("models hosts", append([]string{"--json"}, endpoint...), &hosts, &diagnostics); err != nil {
		t.Fatalf("models hosts: %v\n%s", err, diagnostics.String())
	}
	if !bytes.Contains(hosts.Bytes(), []byte(`"name":"a=b/{c} d"`)) {
		t.Fatalf("models hosts does not list the model: %s", hosts.String())
	}

	output.Reset()
	if err := modelsHostCommand("models unhost", append(slices.Clone(endpoint), store+"/"+object), &output, &diagnostics); err != nil {
		t.Fatalf("models unhost: %v\n%s", err, diagnostics.String())
	}
	if after := inventedFacet(t, options.endpoint, pkg.program); len(after.Recipes) != 0 || len(after.Models) != 0 || !slices.Equal(after.Arguments, pkg.facet.Arguments) {
		t.Fatalf("after models unhost: %+v", after)
	}
}

// TestModelsHostNamesNoPackage answers the ruled sentence when the engine ID
// names a package that takes no model the person adds.
func TestModelsHostNamesNoPackage(t *testing.T) {
	_, options := installInventedPackage(t)
	var output, diagnostics bytes.Buffer
	err := modelsHostCommand("models host", []string{"--engine-id", "other-engine", "--endpoint", options.endpoint, "--timeout", "30s", "s/o"}, &output, &diagnostics)
	if code := exitCode(err); code != oasetup.ExitUsage {
		t.Fatalf("exit %d (%v)", code, err)
	}
	if want := "OpenAbstractions for other-engine serves only the models it offers."; !bytes.Contains(diagnostics.Bytes(), []byte(want)) {
		t.Fatalf("diagnostics %q, want %q", diagnostics.String(), want)
	}
}

// TestModelsHostRefusesARecordAboveOneFrame hosts models with the longest
// names and objects until models host refuses one in a sentence; the
// largest record it accepted fits one own-registration page.
func TestModelsHostRefusesARecordAboveOneFrame(t *testing.T) {
	pkg, options := installInventedPackage(t)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	var refused error
	var diagnostics bytes.Buffer
	for i := 0; i < 70 && refused == nil; i++ {
		name := fmt.Sprintf("%03d-%s", i, strings.Repeat("n", 252))
		object := fmt.Sprintf("%03d-%s", i, strings.Repeat("o", 1015)) + ".gguf"
		var output bytes.Buffer
		diagnostics.Reset()
		refused = modelsHostCommand("models host", append(append([]string{"--as", name}, endpoint...), strings.Repeat("s", 256)+"/"+object), &output, &diagnostics)
	}
	if refused == nil || exitCode(refused) != oasetup.ExitRefusedCall || !strings.Contains(refused.Error(), "holds as many models as it can") {
		t.Fatalf("models host did not refuse a record above the bound: %v\n%s", refused, diagnostics.String())
	}
	facet := inventedFacet(t, options.endpoint, pkg.program)
	if len(facet.Recipes) == 0 {
		t.Fatal("no model was hosted")
	}
	rows := []applications.OwnRegistration{{Name: facet.Name, Revision: strings.Repeat("r", 256), State: applications.OwnRegistrationStateKept,
		Providers: []registration.ProviderFacet{facet}}}
	if size := ownRegistrationPageSize(rows); size > ownRegistrationPageBound {
		t.Fatalf("the largest accepted record encodes to %d bytes, above %d", size, ownRegistrationPageBound)
	}
	t.Logf("%d models hosted; the page encodes to %d bytes", len(facet.Recipes), ownRegistrationPageSize(rows))
}

// TestSetupHostedCheckPassesOnAPackageRecord runs Setup's hosting words
// against an installed package: `models host STORE/OBJECT --as NAME
// --content sha256:HEX`, then `models hosts --json`. The recipe keeps the
// store object with the digest beside it, and the listing carries the
// store, object, name and the pin with its catalogue size, which is what
// Setup's check compares.
func TestSetupHostedCheckPassesOnAPackageRecord(t *testing.T) {
	entries := codeCatalogue(t.Context(), nil)
	if len(entries) == 0 {
		t.Fatal("the reviewed coding catalogue is empty")
	}
	entry := entries[0]
	pkg, options := installInventedPackage(t)
	const name, store, object = "coding", "downloads", "obj-coding.gguf"
	endpoint := []string{"--endpoint", options.endpoint}
	var output, diagnostics bytes.Buffer
	host := append([]string{store + "/" + object, "--as", name, "--content", entry.Digest, "--json", "--timeout", "30s"}, endpoint...)
	if err := modelsHostCommand("models host", host, &output, &diagnostics); err != nil {
		t.Fatalf("models host: %v\n%s", err, diagnostics.String())
	}
	got := inventedFacet(t, options.endpoint, pkg.program)
	wantObjects := []registration.RecipeObject{{Role: "weights", Store: store, Object: object}, {Role: "weights", Digest: entry.Digest}}
	if len(got.Recipes) != 1 || !slices.Equal(got.Recipes[0].Objects, wantObjects) {
		t.Fatalf("recipes after models host: %+v", got.Recipes)
	}
	var hosts bytes.Buffer
	if err := modelsHostCommand("models hosts", append([]string{"--json", "--timeout", "30s"}, endpoint...), &hosts, &diagnostics); err != nil {
		t.Fatalf("models hosts: %v\n%s", err, diagnostics.String())
	}
	var listed []struct{ Name, Store, Object, Content string }
	if err := json.Unmarshal(hosts.Bytes(), &listed); err != nil {
		t.Fatalf("models hosts: %v: %s", err, hosts.String())
	}
	want := entry.Digest + ":" + strconv.FormatInt(entry.DownloadBytes, 10)
	if !slices.ContainsFunc(listed, func(m struct{ Name, Store, Object, Content string }) bool {
		return m.Store == store && m.Object == object && m.Name == name && m.Content == want
	}) {
		t.Fatalf("models hosts lists %+v; Setup looks for %s/%s as %s pinned %s", listed, store, object, name, want)
	}
	// The Panel's Setup test runs its hosted check over this same answer.
	golden, err := os.ReadFile(privateInput(t, "..", "monitor", "testdata", "package-models-hosts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(bytes.TrimSpace(golden), bytes.TrimSpace(hosts.Bytes())) {
		t.Fatalf("models hosts answered\n%s\nthe Panel's test reads\n%s", hosts.String(), golden)
	}
}

// applyPackagePlan writes a models host or unhost plan as the Panel does:
// each replace_registration step through the typed registry.
func applyPackagePlan(t *testing.T, endpoint string, raw []byte) {
	t.Helper()
	var plan modelHostPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatalf("the plan: %v\n%s", err, raw)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Op != "replace_registration" || plan.Steps[0].Expected == "" {
		t.Fatalf("the plan for the package: %+v", plan.Steps)
	}
	spec, err := registration.DecodeRegistrationSpec([]byte(plan.Steps[0].Spec))
	if err != nil {
		t.Fatal(err)
	}
	w := newWaiting(30 * time.Second)
	defer w.stop()
	call, done := w.call()
	defer done()
	registry, err := client.New(endpoint).ResolveRegistryV3(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	if change, err := (registryV3Editor{registry}).Replace(call, plan.Steps[0].Expected, *spec); err != nil || change.Outcome != registration.OutcomeApplied {
		t.Fatalf("writing the plan: %+v %v", change, err)
	}
}

// models host --plan and models unhost --plan answer the installed
// package's edit and write nothing; the edit written as planned hosts the
// model and removes it again.
func TestModelsHostPlansThePackageEdit(t *testing.T) {
	pkg, options := installInventedPackage(t)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	var plan, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", append(append([]string{"--plan", "--as", "qwen"}, endpoint...), "s/o.gguf"), &plan, &diagnostics); err != nil {
		t.Fatalf("models host --plan: %v\n%s", err, diagnostics.String())
	}
	if before := inventedFacet(t, options.endpoint, pkg.program); len(before.Recipes) != 0 {
		t.Fatalf("the plan wrote the package: %+v", before.Recipes)
	}
	applyPackagePlan(t, options.endpoint, plan.Bytes())
	if after := inventedFacet(t, options.endpoint, pkg.program); len(after.Recipes) != 1 || after.Recipes[0].Model != "qwen" {
		t.Fatalf("after the planned host: %+v", after.Recipes)
	}
	plan.Reset()
	if err := modelsHostCommand("models unhost", append(append([]string{"--plan"}, endpoint...), "s/o.gguf"), &plan, &diagnostics); err != nil {
		t.Fatalf("models unhost --plan: %v\n%s", err, diagnostics.String())
	}
	applyPackagePlan(t, options.endpoint, plan.Bytes())
	if after := inventedFacet(t, options.endpoint, pkg.program); len(after.Recipes) != 0 || len(after.Models) != 0 {
		t.Fatalf("after the planned unhost: %+v", after)
	}
}

// writeGGUFPartManifest writes the engine template's manifest into root with
// one required part, weights, that reads GGUF: a package that takes the
// models a person adds.
func writeGGUFPartManifest(t *testing.T, root string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "adopters", "engine-template", "manifest", enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["parts"] = []map[string]any{{"role": "weights", "formats": []string{"gguf"}, "required": true, "loans": []string{"path"}}}
	out, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), out, 0o600); err != nil {
		t.Fatal(err)
	}
}

// A context the Panel chooses reaches a package as engine words: models host
// --engine-arg puts each word on the package facet's arguments unread, and a
// later choice replaces the earlier one.
func TestModelsHostPassesEngineWordsToThePackage(t *testing.T) {
	pkg, options := installInventedPackage(t)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	for _, size := range []string{"32768", "8192"} {
		var output, diagnostics bytes.Buffer
		args := append(append([]string{"--engine-arg=--ctx-size", "--engine-arg=" + size}, endpoint...), "s/o.gguf")
		if err := modelsHostCommand("models host", args, &output, &diagnostics); err != nil {
			t.Fatalf("models host --ctx-size %s: %v\n%s", size, err, diagnostics.String())
		}
		want := append(slices.Clone(pkg.facet.Arguments), "--engine-arg=--ctx-size", "--engine-arg="+size)
		if got := inventedFacet(t, options.endpoint, pkg.program); !slices.Equal(got.Arguments, want) {
			t.Fatalf("arguments after --ctx-size %s: %q, want %q", size, got.Arguments, want)
		}
	}
}

// packageRefusedWord is an engine word the invented package's rules refuse.
const packageRefusedWord = "--not-an-engine-option"

// packageDeclareStandIn is the invented package's declare command: it
// refuses packageRefusedWord in the model server library's words.
func packageDeclareStandIn(args []string) int {
	if slices.Contains(args, "--engine-arg="+packageRefusedWord) {
		fmt.Fprintf(os.Stderr, "modelhostd declare: --engine-arg: this engine takes no option %s\n", packageRefusedWord)
		return 2
	}
	return 0
}

// models host refuses an engine word the package's own rules refuse, with
// the package's reason, and leaves the registration as it was.
func TestModelsHostRefusesAWordThePackageRefuses(t *testing.T) {
	pkg, options := installInventedPackage(t)
	// The invented package is unsigned; it stands in for a signed one.
	saved := packageVerified
	t.Cleanup(func() { packageVerified = saved })
	packageVerified = func(r registration.Registration) bool { return identity.SamePathName(r.Spec.Program, pkg.program) }
	var output, diagnostics bytes.Buffer
	args := []string{"--engine-arg=" + packageRefusedWord, "--endpoint", options.endpoint, "--timeout", "30s", "s/o.gguf"}
	err := modelsHostCommand("models host", args, &output, &diagnostics)
	if code := exitCode(err); code != oasetup.ExitUsage {
		t.Fatalf("exit %d (%v)", code, err)
	}
	if want := "this engine takes no option " + packageRefusedWord; !strings.Contains(diagnostics.String(), want) {
		t.Fatalf("diagnostics %q, want the package's reason %q", diagnostics.String(), want)
	}
	if got := inventedFacet(t, options.endpoint, pkg.program); len(got.Recipes) != 0 || !slices.Equal(got.Arguments, pkg.facet.Arguments) {
		t.Fatalf("the refused words changed the package: %+v", got)
	}
}
