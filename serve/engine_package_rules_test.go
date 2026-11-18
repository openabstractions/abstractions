package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// enginePackageFixture writes a packed oa-ipc engine package for this
// platform whose manifest declares device: its one build holds a small
// program file with its real size and digest. The program never runs.
func enginePackageFixture(t *testing.T, name, device string) string {
	t.Helper()
	return boundPackageFixture(t, name, device, map[string]any{"kind": "oa-ipc"})
}

// boundPackageFixture is enginePackageFixture with the manifest's binding.
func boundPackageFixture(t *testing.T, name, device string, binding map[string]any) string {
	t.Helper()
	stage := t.TempDir()
	dir := filepath.Join(stage, name)
	system, arch := runtime.GOOS, runtime.GOARCH
	if system == "darwin" {
		system = "macos"
	}
	if arch == "amd64" {
		arch = "x64"
	}
	program := name
	if runtime.GOOS == "windows" {
		program += ".exe"
	}
	build := filepath.Join(dir, system+"-"+arch+"-cpu")
	if err := os.MkdirAll(build, 0o700); err != nil {
		t.Fatal(err)
	}
	body := []byte("not an engine: engine check never reaches a call\n")
	if err := os.WriteFile(filepath.Join(build, program), body, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	manifest := map[string]any{
		"name": name, "version": "0.1.0", "publisher": "OpenAbstractions tests",
		"serves":  []string{"abstraction.inference/chat@3"},
		"binding": binding,
		"builds": []any{map[string]any{"os": system, "arch": arch, "backend": "cpu", "program": program,
			"files": []any{map[string]any{"path": program, "size": len(body), "sha256": hex.EncodeToString(sum[:])}}}},
		"arguments": []any{map[string]any{"words": []string{"--endpoint", "{endpoint}"}}},
		"parts":     []any{},
		"resources": map[string]any{"device": device},
	}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "oa-engine.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(trustedpathtest.PlaceTree(t, stage), name)
}

// servePackageDeclaration declares the model host serving pkg by path, as
// engine check declares a package.
func servePackageDeclaration(name, modelhostd, pkg string, resources ...string) wire.Declaration {
	return wire.Declaration{Name: name, Program: modelhostd, Endpoint: name,
		Arguments: []string{servePackageCommand, "--endpoint", providerEndpointToken, "--package", pkg},
		Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@3"},
		Resources: append([]string{"profile:chat"}, resources...), Models: []string{name}, Activation: wire.ActivationOnDemand}
}

// fakeModelhostd names a modelhostd beside nothing: a declaration's program,
// never started by these tests.
func fakeModelhostd(t *testing.T) string {
	t.Helper()
	name := "modelhostd"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("not modelhostd\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return identity.CanonicalProgramPath(filepath.Clean(trustedpathtest.PlaceFile(t, path)))
}

func declareOn(t *testing.T, endpoint string, d wire.Declaration) wire.DeclarationChange {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	registry, err := fixtureMachine(t, endpoint).ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err != nil || list.Outcome != wire.DeclarationListOutcomePage {
		t.Fatalf("declarations: %+v %v", list.Outcome, err)
	}
	change, err := registry.WithContext(ctx).Declare(list.Revision, d)
	if err != nil {
		t.Fatal(err)
	}
	return change
}

// declareOnRuntime declares d on the runtime options start and prints the
// runtime's records when the Declare answers unavailable.
func declareOnRuntime(t *testing.T, options runtimeFlags, d wire.Declaration) wire.DeclarationChange {
	t.Helper()
	change := declareOn(t, options.endpoint, d)
	if change.Outcome == wire.DeclarationEditOutcomeUnavailable {
		logRuntimeRecords(t, options.out)
	}
	return change
}

// logRuntimeRecords prints the text of every records file under out.
func logRuntimeRecords(t *testing.T, out string) {
	t.Helper()
	err := filepath.WalkDir(out, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		t.Logf("runtime records %s:\n%s", path, data)
		return nil
	})
	if err != nil {
		t.Logf("runtime records under %s: %v", out, err)
	}
}

func declarationState(t *testing.T, endpoint, name string) *wire.DeclarationState {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	registry, err := fixtureMachine(t, endpoint).ResolveRegistry(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	list, err := registry.WithContext(ctx).Declarations()
	if err != nil {
		t.Fatal(err)
	}
	for i := range list.Declarations {
		if list.Declarations[i].Declaration.Name == name {
			return &list.Declarations[i]
		}
	}
	return nil
}

// ruleOn reads program's rule on action and resource in the runtime at
// endpoint, whose operator this test binary is.
func ruleOn(t *testing.T, endpoint, program, action, resource string) rightswire.RuleRead {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	operator, err := fixtureMachine(t, endpoint).ResolveRightsOperator(ctx, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	read, err := operator.ReadRuleContext(ctx, rights.Subject{Account: account.Uid, Program: program}, action, resource)
	if err != nil {
		t.Fatal(err)
	}
	return read
}

// Architect ruling 48.4: a runtime other than engine check's refuses an
// engine package served by path. A Declare reads forbidden with
// engine-package:by-path, and a declaration written into the state folder
// another way reads refused with that reason, is never started and gets no
// rule, not even for the card it names.
func TestAPackageByPathIsRefusedOnAPersonsRuntime(t *testing.T) {
	modelhostd := fakeModelhostd(t)
	pkg := enginePackageFixture(t, "cpu-engine", "cpu")
	options, _ := isolatedRuntime(t)
	// Initialize the policy on fresh state before adding a saved declaration.
	stop := startInferenceRuntime(t, options)
	stop()

	written := providerFile{Version: providerFileVersion, Source: declarationSourceOperator,
		Declaration: declarationOf(servePackageDeclaration("written-package", modelhostd, pkg, "card:0"))}
	data, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	providers := filepath.Join(options.stateDir, providersDir)
	if err := os.MkdirAll(providers, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(providers, "written-package.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	startInferenceRuntime(t, options)

	change := declareOnRuntime(t, options, servePackageDeclaration("declared-package", modelhostd, pkg))
	if change.Outcome != wire.DeclarationEditOutcomeForbidden || change.Reason != enginePackageByPathReason {
		t.Fatalf("Declare of a package by path: %s %q, want forbidden %q", change.Outcome, change.Reason, enginePackageByPathReason)
	}
	if state := declarationState(t, options.endpoint, "declared-package"); state != nil {
		t.Fatalf("the refused declaration is listed: %+v", state)
	}
	state := declarationState(t, options.endpoint, "written-package")
	if state == nil {
		t.Fatal("the declaration in the state folder is not listed")
	}
	if state.Readiness != wire.DeclarationReadinessRefused || state.Why != enginePackageByPathReason {
		t.Fatalf("the declaration in the state folder reads %s %q, want refused %q", state.Readiness, state.Why, enginePackageByPathReason)
	}
	for _, resource := range []string{resourceMemory, "card:0", resourceservice.ResourceAwake} {
		if read := ruleOn(t, options.endpoint, modelhostd, resourceservice.ActionHold, resource); read.Outcome != rightswire.RuleReadOutcomeUnknown {
			t.Errorf("the refused package's program holds %s: %s %+v", resource, read.Outcome, read.Record)
		}
	}
}

// Facade FAC-R3 (architect ruling 48.1), on engine check's own runtime
// (--engine-check): a package whose manifest declares device cpu has its
// program hold memory, an npu package npu:0, each written by the runtime at
// Declare with why "provider add"; a gpu package holds the card its
// declaration names and no memory.
func TestAnEnginePackageHoldsTheResourceItsDeviceNames(t *testing.T) {
	options, _ := isolatedRuntime(t)
	options.engineCheck = true
	startInferenceRuntime(t, options)
	for _, c := range []struct {
		device, holds string
		cards         []string
	}{
		{"cpu", resourceMemory, nil},
		{"npu", resourceNPU0, nil},
		{"gpu", "card:0", []string{"card:0"}},
	} {
		t.Run(c.device, func(t *testing.T) {
			modelhostd := fakeModelhostd(t)
			name := c.device + "-engine"
			change := declareOnRuntime(t, options, servePackageDeclaration(name, modelhostd, enginePackageFixture(t, name, c.device), c.cards...))
			if change.Outcome != wire.DeclarationEditOutcomeApplied {
				t.Fatalf("Declare on engine check's runtime: %s %q", change.Outcome, change.Reason)
			}
			read := ruleOn(t, options.endpoint, modelhostd, resourceservice.ActionHold, c.holds)
			if read.Outcome != rightswire.RuleReadOutcomeFound || read.Record == nil || !read.Record.Rule.Permit || read.Record.Why != providerAddWhy {
				t.Fatalf("hold on %s: %s %+v", c.holds, read.Outcome, read.Record)
			}
			for _, other := range []string{resourceMemory, resourceNPU0} {
				if other == c.holds {
					continue
				}
				if read := ruleOn(t, options.endpoint, modelhostd, resourceservice.ActionHold, other); read.Outcome != rightswire.RuleReadOutcomeUnknown {
					t.Errorf("a %s package's program holds %s: %s", c.device, other, read.Outcome)
				}
			}
		})
	}
}

// --engine-check is accepted only by an isolated runtime whose state folder
// is an engine check scratch folder's runtime folder.
func TestEngineCheckFlagNeedsAnIsolatedRuntimeInTheScratchRoot(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	t.Setenv("TMPDIR", temp)
	root, err := engineCheckScratchRoot()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "0123456789abcdef0123", "runtime")
	if _, err := parseRuntime([]string{"--engine-check", "--state-dir", state}, &strings.Builder{}); err == nil || !strings.Contains(err.Error(), "--engine-check") {
		t.Fatalf("--engine-check without --isolated: %v", err)
	}
	endpointFor := func(service string) (string, error) { return testPipe("oa-engine-flag", service), nil }
	for _, outside := range []string{filepath.Join(temp, "state"), root, filepath.Join(root, "not-a-check", "runtime"), filepath.Join(root, "0123456789abcdef0123", "state")} {
		_, err := parseRuntimeWithEndpoints([]string{"--isolated", "engine-check-0123456789", "--state-dir", outside, "--engine-check"}, &strings.Builder{}, endpointFor, endpointFor)
		if err == nil || !strings.Contains(err.Error(), "engine check scratch folder") {
			t.Fatalf("--engine-check with the state %s: %v", outside, err)
		}
	}
	options, err := parseRuntimeWithEndpoints([]string{"--isolated", "engine-check-0123456789", "--state-dir", state, "--engine-check"}, &strings.Builder{}, endpointFor, endpointFor)
	if err != nil || !options.engineCheck {
		t.Fatalf("--engine-check with --isolated: %+v %v", options.engineCheck, err)
	}
}
