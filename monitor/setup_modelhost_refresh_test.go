package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// An upgrade leaves the hosted models' declaration as the earlier version
// wrote it: the earlier pin's engine and no lender (the 0.9.0 preview's cold
// 35B turn read the model file for 128 s). At Presenter start the model host
// stages the installed pin's bundled engine and writes the plan of `models
// host` over the hosted models with that engine and modelhostd, which
// declares residencyd ahead of the model host. With no hosted model nothing
// runs.
func TestAnUpgradeDeclaresTheHostedModelsAgainWithTheInstalledEngineAndLender(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("the bundled engine is qualified for Windows x64 only")
	}
	base := t.TempDir()
	tools := filepath.Join(base, "OA", "tools")
	programs := modelHostPrograms{ModelHost: filepath.Join(tools, "modelhostd.exe"), Inventory: filepath.Join(tools, "inventoryd.exe")}
	bundle := []byte("the reduced bundle")
	sum := sha256.Sum256(bundle)
	pin := modelHostPin{Release: "b10825-oa.1", Archive: "llama-b10825-oa.1-build-win-vulkan-x64.zip", SHA256: strings.Repeat("a", 64),
		Bundle:    modelHostBundlePin{Name: "llama-b10825-oa.1-win-vulkan-x64.zip", Size: int64(len(bundle)), SHA256: hex.EncodeToString(sum[:])},
		EngineDir: filepath.Join(base, "data", "OpenAbstractions", "engines", "llama.cpp-b10825-oa.1")}
	for _, dir := range []string{pin.EngineDir, filepath.Dir(modelHostBundledArchivePath(programs, pin))} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(modelHostBundledArchivePath(programs, pin), bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	home := setup.Home{Config: filepath.Join(base, "config"), Data: filepath.Join(base, "data")}
	// The earlier version's receipt names the earlier pin's engine.
	earlier, err := json.Marshal(modelHostEngineReceipt{Format: 1, Release: "b10825", Source: "bundle", Archive: "llama-b10825-oa-win-vulkan-x64.zip",
		SHA256: strings.Repeat("b", 64), EngineDir: filepath.Join(base, "data", "OpenAbstractions", "engines", "llama.cpp-b10825"),
		Engine: filepath.Join(base, "data", "OpenAbstractions", "engines", "llama.cpp-b10825", "llama-server.exe")})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeModelHostRecord(modelHostEngineReceiptPath(home), earlier); err != nil {
		t.Fatal(err)
	}

	engine := filepath.Join(pin.EngineDir, "llama-server.exe")
	residency := fwire.EncodePinnedDeclaration(&fwire.PinnedDeclaration{Declaration: fwire.Declaration{Name: "residency", Program: filepath.Join(tools, "residencyd.exe"),
		Arguments: []string{"serve", "--endpoint", "residency"}, Endpoint: "residency", Transport: fwire.DeclarationTransportNative,
		Contracts: []string{"abstraction.storage/loan@1"}, Resources: []string{}, Models: []string{}, Activation: fwire.ActivationOnDemand}})
	plan, err := json.Marshal(modelHostPlan{Steps: []modelHostPlanStep{{Op: "declare", Revision: "read-1", Pinned: strings.TrimSuffix(string(residency), "\n")}}})
	if err != nil {
		t.Fatal(err)
	}
	savedFolder, savedRegistry := modelHostPlanFolder, modelHostPanelRegistry
	t.Cleanup(func() { modelHostPlanFolder, modelHostPanelRegistry = savedFolder, savedRegistry })
	modelHostPlanFolder = func() string { return tools }
	registry := &fakeModelHostRegistry{}
	modelHostPanelRegistry = func(context.Context) (modelHostRegistry, error) { return registry, nil }

	p := newTestPanel(t)
	var engineCommands, planned [][]string
	p.modelHostCLI = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		engineCommands = append(engineCommands, slices.Clone(args))
		if args[1] == "install" {
			return []byte("installed llama.cpp b10825-oa.1; pass --engine " + engine + "\n"), nil
		}
		return []byte("engine is pinned\n"), nil
	}
	hosted := `[{"Name":"qwen3.6-35b-a3b","Store":"oa-chat","Object":"object","Content":"sha256:` + strings.Repeat("c", 64) + `:1"}]`
	p.modelHostOA = func(_ context.Context, args ...string) ([]byte, error) {
		if slices.Equal(args[:2], []string{"models", "hosts"}) {
			return []byte(hosted), nil
		}
		planned = append(planned, slices.Clone(args))
		return plan, nil
	}

	if err := p.refreshModelHost(context.Background(), home, programs, pin); err != nil {
		t.Fatal(err)
	}
	if len(engineCommands) == 0 || engineCommands[0][1] != "install" || !slices.Contains(engineCommands[0], modelHostBundledArchivePath(programs, pin)) {
		t.Fatalf("the installed pin's bundle was not staged: %q", engineCommands)
	}
	want := []string{"models", "host", "--engine", engine, "--program", programs.ModelHost, "--json", "--timeout", "30s", "--plan"}
	if len(planned) != 1 || !slices.Equal(planned[0], want) {
		t.Fatalf("planned %q, want %q", planned, want)
	}
	if !slices.Equal(registry.edits, []string{"declare:residency@read-1"}) {
		t.Fatalf("the Panel wrote %v, want residency declared", registry.edits)
	}

	// The engine is now this pin's; a second start plans with it and stages nothing.
	engineCommands, planned, registry.edits = nil, nil, nil
	if err := p.refreshModelHost(context.Background(), home, programs, pin); err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(engineCommands, func(c []string) bool { return c[1] == "install" }) || len(planned) != 1 {
		t.Fatalf("a second start staged %q and planned %q", engineCommands, planned)
	}

	// With no hosted model nothing is staged or planned.
	hosted, engineCommands, planned = "[]", nil, nil
	if err := p.refreshModelHost(context.Background(), home, programs, pin); err != nil || len(engineCommands) != 0 || len(planned) != 0 {
		t.Fatalf("with no hosted model: %v, staged %q, planned %q", err, engineCommands, planned)
	}
}

// The Presenter starts from the installation's tools folder as
// "OpenAbstractions Presenter.exe". At its start the real ModelHost feature
// check reads that installation (preview .6 accepted only the Panel's name,
// and the hosted models stayed on b10825); the reconcile then stages the
// installed pin's bundled engine and declares the hosted models again. A
// program outside a tools folder skips with one log line.
func TestThePresenterStartReconcilesTheHostedModelsOfItsInstallation(t *testing.T) {
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		t.Skip("the bundled engine is qualified for Windows x64 only")
	}
	base := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(base, "roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(base, "local"))
	setup.UseUserState()
	home, err := setup.CurrentHome()
	if err != nil || home.Isolated || !strings.HasPrefix(home.Data, base) {
		t.Fatalf("home %+v, %v", home, err)
	}
	root := filepath.Join(base, "OA")
	tools := filepath.Join(root, "tools")
	programs := modelHostPrograms{ModelHost: filepath.Join(tools, "modelhostd.exe"), Inventory: filepath.Join(tools, "inventoryd.exe")}
	if err := os.MkdirAll(filepath.Join(tools, "engines", modelhost.ChatPackage), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, program := range []string{programs.ModelHost, programs.Inventory} {
		if err := os.WriteFile(program, []byte("inert"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// The pin is the one modelhostd engine pin --json publishes: OA's own
	// build, with no archive URL (preview .5 refused it, and the hosted
	// models stayed on b10825). Only the bundle is this test's reduced one.
	compiled, ok := modelhost.PinnedEngine("windows", "amd64")
	if !ok {
		t.Fatal("no llama.cpp pin for windows/amd64")
	}
	info := compiled.Info()
	bundle := []byte("the reduced bundle")
	sum := sha256.Sum256(bundle)
	info.Bundle.SizeBytes, info.Bundle.SHA256 = int64(len(bundle)), hex.EncodeToString(sum[:])
	release, bundleName := info.Release, info.Bundle.Name
	if err := os.WriteFile(modelhost.LocalCopy(tools, modelhost.ChatPackage, bundleName), bundle, 0o600); err != nil {
		t.Fatal(err)
	}
	pinBytes, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	pinJSON := string(pinBytes)
	earlier := filepath.Join(home.Data, "OpenAbstractions", "engines", "llama.cpp-b10825")
	receipt, err := json.Marshal(modelHostEngineReceipt{Format: 1, Release: "b10825", Source: "bundle", Archive: "llama-b10825-oa-win-vulkan-x64.zip",
		SHA256: strings.Repeat("b", 64), EngineDir: earlier, Engine: filepath.Join(earlier, "llama-server.exe")})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeModelHostRecord(modelHostEngineReceiptPath(home), receipt); err != nil {
		t.Fatal(err)
	}

	plan, err := json.Marshal(modelHostPlan{Steps: []modelHostPlanStep{}})
	if err != nil {
		t.Fatal(err)
	}
	savedFolder, savedRegistry := modelHostPlanFolder, modelHostPanelRegistry
	t.Cleanup(func() { modelHostPlanFolder, modelHostPanelRegistry = savedFolder, savedRegistry })
	modelHostPlanFolder = func() string { return tools }
	modelHostPanelRegistry = func(context.Context) (modelHostRegistry, error) { return &fakeModelHostRegistry{}, nil }

	p := newTestPanel(t)
	p.modelHostProgram = filepath.Join(tools, "OpenAbstractions Presenter.exe")
	p.modelHostCore = func(at, feature string) (string, setup.FeatureState, error) {
		if at != root || feature != "ModelHost" {
			t.Errorf("Windows Installer was asked for %s in %q", feature, at)
		}
		return "{11111111-2222-3333-4444-555555555555}", setup.FeatureLocal, nil
	}
	var engineCommands, planned [][]string
	engine := ""
	p.modelHostCLI = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		engineCommands = append(engineCommands, slices.Clone(args))
		switch args[1] {
		case "pin":
			return []byte(pinJSON), nil
		case "install":
			return []byte("installed llama.cpp " + release + "; pass --engine " + engine + "\n"), nil
		}
		return []byte("engine is pinned\n"), nil
	}
	pin, err := parseModelHostPin([]byte(pinJSON), home.Data)
	if err != nil {
		t.Fatal(err)
	}
	engine = filepath.Join(pin.EngineDir, "llama-server.exe")
	if err := os.MkdirAll(pin.EngineDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hosted := `[{"Name":"qwen3.6-35b-a3b","Store":"oa-chat","Object":"object","Content":"sha256:` + strings.Repeat("c", 64) + `:1"}]`
	p.modelHostOA = func(_ context.Context, args ...string) ([]byte, error) {
		if slices.Equal(args[:2], []string{"models", "hosts"}) {
			return []byte(hosted), nil
		}
		planned = append(planned, slices.Clone(args))
		return plan, nil
	}
	var logged strings.Builder
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	p.reconcileModelHost(context.Background())
	if !slices.ContainsFunc(engineCommands, func(c []string) bool {
		return c[1] == "install" && slices.Contains(c, modelhost.LocalCopy(tools, modelhost.ChatPackage, bundleName))
	}) {
		t.Fatalf("the installed pin's bundle was not staged: %q; log %q", engineCommands, logged.String())
	}
	want := []string{"models", "host", "--engine", engine, "--program", programs.ModelHost, "--json", "--timeout", "30s", "--plan"}
	if len(planned) != 1 || !slices.Equal(planned[0], want) {
		t.Fatalf("planned %q, want %q; log %q", planned, want, logged.String())
	}

	// A program outside a tools folder skips with one line that says why.
	engineCommands, planned = nil, nil
	logged.Reset()
	p.modelHostProgram = filepath.Join(base, "OpenAbstractions Presenter.exe")
	p.reconcileModelHost(context.Background())
	if len(engineCommands) != 0 || len(planned) != 0 || strings.Count(logged.String(), "\n") != 1 || !strings.Contains(logged.String(), "not declared again at start: Open the installed") {
		t.Fatalf("outside tools: staged %q, planned %q, log %q", engineCommands, planned, logged.String())
	}
}
