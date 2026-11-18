package main

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

type fakeModelHostRegistry struct {
	edits     []string
	conflicts int
}

func (f *fakeModelHostRegistry) edit(op, revision string) fwire.DeclarationChange {
	f.edits = append(f.edits, op+"@"+revision)
	if f.conflicts > 0 {
		f.conflicts--
		return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeConflict}
	}
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeApplied, Revision: op + "-done"}
}
func (f *fakeModelHostRegistry) DeclarePinned(_ context.Context, revision string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	return f.edit("declare:"+d.Declaration.Name, revision), nil
}
func (f *fakeModelHostRegistry) ReplacePinned(_ context.Context, revision string, d fwire.PinnedDeclaration) (fwire.DeclarationChange, error) {
	return f.edit("replace:"+d.Declaration.Name, revision), nil
}
func (f *fakeModelHostRegistry) Withdraw(_ context.Context, revision, name string) (fwire.DeclarationChange, error) {
	return f.edit("withdraw:"+name, revision), nil
}
func (f *fakeModelHostRegistry) Register(_ context.Context, spec registration.RegistrationSpec) (registration.Change, error) {
	change := f.edit("register:"+spec.Providers[0].Name, "")
	if change.Outcome == fwire.DeclarationEditOutcomeConflict {
		return registration.Change{Outcome: registration.OutcomeConflict}, nil
	}
	return registration.Change{Outcome: registration.OutcomeApplied, Revision: change.Revision}, nil
}
func (f *fakeModelHostRegistry) Replace(_ context.Context, expected string, spec registration.RegistrationSpec) (registration.Change, error) {
	f.edits = append(f.edits, "replace_registration:"+spec.Providers[0].Name+"@"+expected)
	return registration.Change{Outcome: registration.OutcomeApplied, Revision: "replace_registration-done"}, nil
}

// A-SEC6 declarer ruling (FAC-R9): Setup's model host edits run the command
// with --plan and the Panel writes each edit through its own registry
// client, in order, chaining revisions as the command does. A conflict at
// the first edit plans again once; nothing the command printed is written
// by the command itself.
func TestModelHostDeclareWritesThePlanThroughThePanelsRegistry(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "OA", "tools")
	// OA's programs carry .exe on Windows and no suffix elsewhere.
	exe := func(stem string) string {
		if runtime.GOOS == "windows" {
			return stem + ".exe"
		}
		return stem
	}
	pinned := func(name string) string {
		program := map[string]string{"modelhost": filepath.Join(tools, exe("modelhostd")), "pytorch": filepath.Join(tools, exe("pytorchd")),
			"residency": filepath.Join(tools, exe("residencyd"))}[name]
		if program == "" {
			program = filepath.Join(tools, exe("lemonaded"))
		}
		raw := fwire.EncodePinnedDeclaration(&fwire.PinnedDeclaration{Declaration: fwire.Declaration{Name: name, Program: program,
			Arguments: []string{"serve"}, Endpoint: name, Transport: fwire.DeclarationTransportNative, Contracts: []string{}, Resources: []string{},
			Models: []string{}, Activation: fwire.ActivationOnDemand}})
		return strings.TrimSuffix(string(raw), "\n")
	}
	plan, err := json.Marshal(modelHostPlan{Steps: []modelHostPlanStep{
		{Op: "replace", Revision: "read-1", Pinned: pinned("residency")},
		{Op: "declare", Revision: "ignored", Pinned: pinned("residency")},
		{Op: "withdraw", Revision: "ignored", Name: "residency"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	savedFolder := modelHostPlanFolder
	t.Cleanup(func() { modelHostPlanFolder = savedFolder })
	modelHostPlanFolder = func() string { return tools }
	registry := &fakeModelHostRegistry{conflicts: 1}
	saved := modelHostPanelRegistry
	t.Cleanup(func() { modelHostPanelRegistry = saved })
	modelHostPanelRegistry = func(context.Context) (modelHostRegistry, error) { return registry, nil }
	p := newTestPanel(t)
	var commands [][]string
	p.modelHostOA = func(_ context.Context, args ...string) ([]byte, error) {
		commands = append(commands, args)
		return plan, nil
	}
	if err := p.modelHostDeclare(context.Background(), "models", "host", "store/object", "--json"); err != nil {
		t.Fatal(err)
	}
	if len(commands) != 2 || !slices.Contains(commands[0], "--plan") {
		t.Fatalf("commands %v", commands)
	}
	want := []string{"replace:residency@read-1", "replace:residency@read-1", "declare:residency@replace:residency-done", "withdraw:residency@declare:residency-done"}
	if !slices.Equal(registry.edits, want) {
		t.Fatalf("the Panel wrote %v, want %v", registry.edits, want)
	}

	// A plan that names another provider writes nothing. pytorchd lives in
	// the Diffusers Image package root, whose declaration names it, so the
	// Panel declares pytorch for no program of its own folder, 0.9.0's
	// tools\pytorchd.exe included.
	for _, other := range []modelHostPlanStep{{Op: "declare", Revision: "r", Pinned: pinned("lemonade-image")},
		{Op: "declare", Revision: "r", Pinned: pinned("pytorch")}, {Op: "withdraw", Revision: "r", Name: "pytorch"}} {
		registry.edits = nil
		raw, err := json.Marshal(modelHostPlan{Steps: []modelHostPlanStep{other}})
		if err != nil {
			t.Fatal(err)
		}
		p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return raw, nil }
		if err := p.modelHostDeclare(context.Background(), "models", "host", "store/object"); err == nil || len(registry.edits) != 0 {
			t.Fatalf("a plan %+v: %v, wrote %v", other, err, registry.edits)
		}
	}
	p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return plan, nil }

	// A plan whose program sits outside this Panel's folder, or is no
	// program the table lists for the name, writes nothing. The llama.cpp
	// package declares modelhost itself; the Panel declares it for no
	// program, 0.9.0's modelhostd included.
	for _, program := range []string{filepath.Join(root, "Elsewhere", exe("pytorchd")), filepath.Join(tools, exe("lemonaded")), filepath.Join(tools, exe("modelhostd"))} {
		registry.edits = nil
		raw := fwire.EncodePinnedDeclaration(&fwire.PinnedDeclaration{Declaration: fwire.Declaration{Name: "modelhost", Program: program,
			Arguments: []string{"serve"}, Endpoint: "modelhost", Transport: fwire.DeclarationTransportNative, Contracts: []string{}, Resources: []string{},
			Models: []string{}, Activation: fwire.ActivationOnDemand}})
		foreign, err := json.Marshal(modelHostPlan{Steps: []modelHostPlanStep{{Op: "replace", Revision: "r", Pinned: strings.TrimSuffix(string(raw), "\n")}}})
		if err != nil {
			t.Fatal(err)
		}
		p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return foreign, nil }
		if err := p.modelHostDeclare(context.Background(), "models", "host", "store/object"); err == nil || len(registry.edits) != 0 {
			t.Fatalf("a plan naming %s: %v, wrote %v", program, err, registry.edits)
		}
	}
	p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return plan, nil }

	// A refused later edit stops the plan and names the refusal.
	registry.edits = nil
	failing := &failingModelHostRegistry{fakeModelHostRegistry: registry}
	modelHostPanelRegistry = func(context.Context) (modelHostRegistry, error) { return failing, nil }
	if err := p.modelHostDeclare(context.Background(), "models", "host", "store/object"); err == nil || errors.Is(err, errModelHostPlanConflict) {
		t.Fatalf("a refused withdraw: %v", err)
	}
}

type failingModelHostRegistry struct{ *fakeModelHostRegistry }

func (f *failingModelHostRegistry) Withdraw(context.Context, string, string) (fwire.DeclarationChange, error) {
	return fwire.DeclarationChange{Outcome: fwire.DeclarationEditOutcomeForbidden}, nil
}

// Architect ruling R1 of 2026-11-24: the Panel declares model residency in
// the model host's plans, ahead of modelhost, and withdraws it with the last
// engine provider. Its program must be the table's residencyd in this
// Panel's own folder.
func TestModelHostDeclareWritesResidencyFromThePanelsFolderOnly(t *testing.T) {
	root := t.TempDir()
	tools := filepath.Join(root, "OA", "tools")
	exe := func(stem string) string {
		if runtime.GOOS == "windows" {
			return stem + ".exe"
		}
		return stem
	}
	pinned := func(name, program string) string {
		raw := fwire.EncodePinnedDeclaration(&fwire.PinnedDeclaration{Declaration: fwire.Declaration{Name: name, Program: program,
			Arguments: []string{"serve", "--endpoint", "residency"}, Endpoint: name, Transport: fwire.DeclarationTransportNative,
			Contracts: []string{"abstraction.storage/loan@1"}, Resources: []string{}, Models: []string{}, Activation: fwire.ActivationOnDemand}})
		return strings.TrimSuffix(string(raw), "\n")
	}
	savedFolder, saved := modelHostPlanFolder, modelHostPanelRegistry
	t.Cleanup(func() { modelHostPlanFolder, modelHostPanelRegistry = savedFolder, saved })
	modelHostPlanFolder = func() string { return tools }
	registry := &fakeModelHostRegistry{}
	modelHostPanelRegistry = func(context.Context) (modelHostRegistry, error) { return registry, nil }
	p := newTestPanel(t)
	run := func(steps ...modelHostPlanStep) error {
		plan, err := json.Marshal(modelHostPlan{Steps: steps})
		if err != nil {
			t.Fatal(err)
		}
		p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return plan, nil }
		return p.modelHostDeclare(context.Background(), "models", "host", "store/object")
	}

	if err := run(modelHostPlanStep{Op: "declare", Revision: "read-1", Pinned: pinned("residency", filepath.Join(tools, exe("residencyd")))}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"declare:residency@read-1"}; !slices.Equal(registry.edits, want) {
		t.Fatalf("the Panel wrote %v, want %v", registry.edits, want)
	}
	registry.edits = nil
	if err := run(modelHostPlanStep{Op: "withdraw", Revision: "read-2", Name: "residency"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"withdraw:residency@read-2"}; !slices.Equal(registry.edits, want) {
		t.Fatalf("the Panel withdrew %v, want %v", registry.edits, want)
	}

	// residency for a program outside the Panel's folder, or for another
	// shipped program, writes nothing.
	for _, program := range []string{filepath.Join(root, "Elsewhere", exe("residencyd")), filepath.Join(tools, exe("modelhostd"))} {
		registry.edits = nil
		if err := run(modelHostPlanStep{Op: "declare", Revision: "r", Pinned: pinned("residency", program)}); err == nil || len(registry.edits) != 0 {
			t.Fatalf("a plan naming residency for %s: %v, wrote %v", program, err, registry.edits)
		}
	}
}

// The Panel writes the plan of an installed engine package's hosted models:
// a replace_registration of a program in a package root of its engines
// folder. The same edit of a program anywhere else writes nothing.
func TestModelHostDeclareWritesAnInstalledPackagesPlan(t *testing.T) {
	tools := filepath.Join(t.TempDir(), "OA", "tools")
	exe := func(stem string) string {
		if runtime.GOOS == "windows" {
			return stem + ".exe"
		}
		return stem
	}
	savedFolder, saved := modelHostPlanFolder, modelHostPanelRegistry
	t.Cleanup(func() { modelHostPlanFolder, modelHostPanelRegistry = savedFolder, saved })
	modelHostPlanFolder = func() string { return tools }
	registry := &fakeModelHostRegistry{}
	modelHostPanelRegistry = func(context.Context) (modelHostRegistry, error) { return registry, nil }
	p := newTestPanel(t)
	plan := func(program string) []byte {
		spec := registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{{Name: "modelhost", Arguments: []string{"serve"},
			Endpoint: "modelhost", Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
			Resources: []string{}, Models: []registration.ScopedModel{{Modality: "chat", Model: "qwen"}}, RequiredExtensions: []registration.RequiredExtension{},
			Engines: []registration.EngineFact{{ID: "llamacpp", Name: "llama.cpp"}}, Recipes: []registration.ModelRecipe{{Model: "qwen", Engine: "llamacpp",
				Modalities: []string{"chat"}, Objects: []registration.RecipeObject{{Role: "model", Store: "s", Object: "o"}}}}}},
			Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
		raw, err := json.Marshal(modelHostPlan{Steps: []modelHostPlanStep{{Op: "replace_registration", Expected: "rev-1",
			Spec: strings.TrimSuffix(string(registration.EncodeRegistrationSpec(&spec)), "\n")}}})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	installed := filepath.Join(tools, "engines", "llamacpp", exe("llamacpp-provider"))
	p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return plan(installed), nil }
	if err := p.modelHostDeclare(context.Background(), "models", "host", "s/o"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"replace_registration:modelhost@rev-1"}; !slices.Equal(registry.edits, want) {
		t.Fatalf("the Panel wrote %v, want %v", registry.edits, want)
	}
	for _, program := range []string{filepath.Join(tools, exe("llamacpp-provider")), filepath.Join(tools, "engines", "llamacpp", "bin", exe("llamacpp-provider")),
		filepath.Join(t.TempDir(), "engines", "llamacpp", exe("llamacpp-provider"))} {
		registry.edits = nil
		p.modelHostOA = func(context.Context, ...string) ([]byte, error) { return plan(program), nil }
		if err := p.modelHostDeclare(context.Background(), "models", "host", "s/o"); err == nil || len(registry.edits) != 0 {
			t.Fatalf("a plan for %s: %v, wrote %v", program, err, registry.edits)
		}
	}
}
