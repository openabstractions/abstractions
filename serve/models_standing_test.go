package main

import (
	"context"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A fresh installation with one GGUF in a store the inventory reads: the
// runtime declares OA's model host for it, with its lender, and both carry
// product standing. The person then withdraws the model host, and a model
// found later brings back no declaration.
func TestTheRuntimeDeclaresTheStandingModelHostUntilThePersonWithdrawsIt(t *testing.T) {
	registry, caller := registryObserverFixture(t)
	p := registry.providers
	ctx := context.Background()

	machine := t.TempDir()
	exe := func(name string) string {
		if runtime.GOOS == "windows" {
			return name + ".exe"
		}
		return name
	}
	for _, name := range []string{"modelhostd", residencyProgram} {
		if err := os.WriteFile(filepath.Join(machine, exe(name)), []byte("stand-in"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	declarations := filepath.Join(machine, "declarations")
	if err := os.Mkdir(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	savedFolder, savedFolders, savedEngine, savedInstallation := standingInstallFolder, standingInstallFolders, standingEngine, p.installation
	t.Cleanup(func() {
		standingInstallFolder, standingInstallFolders, standingEngine, p.installation = savedFolder, savedFolders, savedEngine, savedInstallation
	})
	standingInstallFolder = func() string { return machine }
	standingInstallFolders = func() []string { return []string{machine} }
	standingEngine = func() (string, error) { return filepath.Join(t.TempDir(), "llama-server.exe"), nil }
	p.installation = declarations

	smol := heldGGUF("lmstudio", "sha256:bb", "sha256:bb", map[string]string{"family": "smollm2-135m"})
	composed := storageservice.ComposedInventory{Stores: readStores("lmstudio"), Manifests: []content.ManifestHolders{smol}}
	idle := func(string, string) bool { return false }
	if wrote, err := p.reconcileModelHost(ctx, composed, idle); err != nil || wrote == "" {
		t.Fatalf("reconcile on a fresh installation: %q %v", wrote, err)
	}
	files, revision, err := p.read()
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]providerFile{}
	for _, f := range files {
		declared[f.Declaration.Name] = f
	}
	host, ok := declared[modelHostName]
	if !ok || host.DeclaredBy != declaredByStanding || !p.shippedProvider(host) {
		t.Fatalf("model host %+v, want the runtime's standing declaration with product standing", host)
	}
	if got := names(hostedIn(host.Declaration)); !slices.Equal(got, []string{"smollm2-135m=lmstudio/sha256:bb"}) {
		t.Fatalf("hosted %v", got)
	}
	if lender, ok := declared[residencyName]; !ok || !p.shippedProvider(lender) {
		t.Fatalf("residency %+v, want the standing lender", lender)
	}

	// The same declaration from a copy of modelhostd outside the
	// per-machine folder has no standing.
	moved := host
	moved.Declaration.Program = filepath.Join(t.TempDir(), exe("modelhostd"))
	if standingDeclaration(moved) {
		t.Fatal("a modelhostd outside the per-machine folder read as standing")
	}

	if change := registry.Withdraw(ctx, caller, revision, modelHostName); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("withdraw: %+v", change)
	}
	qwen := heldGGUF("lmstudio", "sha256:aa", "sha256:aa", map[string]string{"family": "qwen2.5-0.5b"})
	composed.Manifests = append(composed.Manifests, qwen)
	if wrote, err := p.reconcileModelHost(ctx, composed, idle); err != nil || wrote != "" {
		t.Fatalf("the runtime declared the withdrawn model host again: %q %v", wrote, err)
	}
	files, _, err = p.read()
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == modelHostName }) {
		t.Fatal("a model host declaration is back after the person withdrew it")
	}
}

// The person removes the standing model host through the typed Registry,
// and a model found later brings back no declaration.
func TestTypedRegistryRemovalKeepsTheStandingModelHostOut(t *testing.T) {
	registry, caller := registryObserverFixture(t)
	p := registry.providers
	ctx := context.Background()
	d := registration1459Directory(t, t.TempDir())
	p.registrationDirectory = func() *applicationDirectory { return d }
	rights := registry.operator.credentials.runtimeRights
	rights.applications = d
	registry.operator.credentials.owner = rights.owner

	stage := t.TempDir()
	for _, name := range []string{"modelhostd", residencyProgram} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		if err := os.WriteFile(filepath.Join(stage, name), []byte("stand-in"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(stage, "declarations"), 0o700); err != nil {
		t.Fatal(err)
	}
	machine := trustedpathtest.PlaceTree(t, stage)
	savedFolder, savedFolders, savedEngine, savedInstallation := standingInstallFolder, standingInstallFolders, standingEngine, p.installation
	t.Cleanup(func() {
		standingInstallFolder, standingInstallFolders, standingEngine, p.installation = savedFolder, savedFolders, savedEngine, savedInstallation
	})
	standingInstallFolder = func() string { return machine }
	standingInstallFolders = func() []string { return []string{machine} }
	standingEngine = func() (string, error) { return filepath.Join(t.TempDir(), "llama-server.exe"), nil }
	p.installation = filepath.Join(machine, "declarations")

	smol := heldGGUF("lmstudio", "sha256:bb", "sha256:bb", map[string]string{"family": "smollm2-135m"})
	composed := storageservice.ComposedInventory{Stores: readStores("lmstudio"), Manifests: []content.ManifestHolders{smol}}
	idle := func(string, string) bool { return false }
	if wrote, err := p.reconcileModelHost(ctx, composed, idle); err != nil || wrote == "" {
		t.Fatalf("reconcile on a fresh installation: %q %v", wrote, err)
	}
	rows, _, _, _, _, err := d.programRegistrations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: modelHostName}
	i := slices.IndexFunc(rows, func(r registration.Registration) bool {
		return slices.ContainsFunc(r.Spec.Providers, func(f registration.ProviderFacet) bool { return f.Name == modelHostName })
	})
	if i < 0 {
		t.Fatalf("no typed registration holds the standing model host: %+v", rows)
	}
	if out := registry.changeProgram(ctx, caller, rows[i].Revision, facet, nil); out.Outcome != registration.OutcomeApplied {
		t.Fatalf("typed remove: %+v", out)
	}
	qwen := heldGGUF("lmstudio", "sha256:aa", "sha256:aa", map[string]string{"family": "qwen2.5-0.5b"})
	composed.Manifests = append(composed.Manifests, qwen)
	if wrote, err := p.reconcileModelHost(ctx, composed, idle); err != nil || wrote != "" {
		t.Fatalf("the runtime declared the removed model host again: %q %v", wrote, err)
	}
}

// The pinned engine folder is missing on a fresh installation: the runtime
// installs the bundled engine before it declares the standing model host, so
// before its first start. A later declaration leaves the installed engine
// alone.
func TestTheStandingModelHostInstallsAMissingEngineBeforeItsFirstStart(t *testing.T) {
	registry, _ := registryObserverFixture(t)
	p := registry.providers
	ctx := context.Background()

	machine := t.TempDir()
	modelhostd := filepath.Join(machine, "modelhostd")
	if runtime.GOOS == "windows" {
		modelhostd += ".exe"
	}
	for _, name := range []string{filepath.Base(modelhostd), residencyProgram} {
		if runtime.GOOS == "windows" && filepath.Ext(name) == "" {
			name += ".exe"
		}
		if err := os.WriteFile(filepath.Join(machine, name), []byte("stand-in"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	engine := filepath.Join(t.TempDir(), "llama.cpp-pinned", "llama-server.exe")
	savedFolder, savedFolders, savedEngine, savedInstall, savedInstallation := standingInstallFolder, standingInstallFolders, standingEngine, standingEngineInstall, p.installation
	t.Cleanup(func() {
		standingInstallFolder, standingInstallFolders, standingEngine, standingEngineInstall, p.installation = savedFolder, savedFolders, savedEngine, savedInstall, savedInstallation
	})
	standingInstallFolder = func() string { return machine }
	standingInstallFolders = func() []string { return []string{machine} }
	standingEngine = func() (string, error) { return engine, nil }
	p.installation = filepath.Join(machine, "declarations")
	if err := os.Mkdir(p.installation, 0o700); err != nil {
		t.Fatal(err)
	}
	var installs []string
	standingEngineInstall = func(_ context.Context, program, target, _ string) error {
		p.mu.Lock()
		files, _, err := p.read()
		p.mu.Unlock()
		if err != nil || slices.ContainsFunc(files, func(f providerFile) bool { return f.Declaration.Name == modelHostName }) {
			t.Errorf("the engine install ran after the model host was declared (%v)", err)
		}
		installs = append(installs, program+" -> "+target)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		return os.WriteFile(target, []byte("engine"), 0o700)
	}

	smol := heldGGUF("lmstudio", "sha256:bb", "sha256:bb", map[string]string{"family": "smollm2-135m"})
	composed := storageservice.ComposedInventory{Stores: readStores("lmstudio"), Manifests: []content.ManifestHolders{smol}}
	idle := func(string, string) bool { return false }
	if wrote, err := p.reconcileModelHost(ctx, composed, idle); err != nil || wrote == "" {
		t.Fatalf("reconcile on a fresh installation: %q %v", wrote, err)
	}
	if want := []string{modelhostd + " -> " + engine}; !slices.Equal(installs, want) {
		t.Fatalf("installs %q, want %q", installs, want)
	}

	qwen := heldGGUF("lmstudio", "sha256:aa", "sha256:aa", map[string]string{"family": "qwen2.5-0.5b"})
	composed.Manifests = append(composed.Manifests, qwen)
	if wrote, err := p.reconcileModelHost(ctx, composed, idle); err != nil || wrote == "" {
		t.Fatalf("reconcile with a second model: %q %v", wrote, err)
	}
	if len(installs) != 1 {
		t.Fatalf("the installed engine was installed again: %q", installs)
	}
}
