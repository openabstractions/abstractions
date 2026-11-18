package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// residencyPlanFixture is a tools folder with modelhostd and pytorchd in it,
// and a way to run `models host` or `models unhost` with --plan over a
// declaration list.
type residencyPlanFixture struct {
	t                    *testing.T
	tools, host, pytorch string
}

func newResidencyPlanFixture(t *testing.T) *residencyPlanFixture {
	f := &residencyPlanFixture{t: t, tools: t.TempDir()}
	f.host, f.pytorch = f.write(modelHostProgram), f.write(pytorchProgram)
	return f
}

func (f *residencyPlanFixture) write(stem string) string {
	f.t.Helper()
	if runtime.GOOS == "windows" {
		stem += ".exe"
	}
	path := filepath.Join(f.tools, stem)
	if err := os.WriteFile(path, []byte("fixture program"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// plan runs the command over list and returns its steps.
func (f *residencyPlanFixture) plan(command string, list wire.DeclarationList, models []hostedModel) []modelHostPlanStep {
	t := f.t
	t.Helper()
	fixture := &modelHostOperatorFixture{page: registration.Page{Outcome: registration.OutcomePage}, outcome: registration.OutcomeApplied}
	plan := &modelHostPlan{Steps: []modelHostPlanStep{}}
	writer, err := newModelHostRegistryWriter(t.Context(), modelHostPlanLegacy{plan}, modelHostPlanTyped{fixture, plan})
	if err != nil {
		t.Fatal(err)
	}
	w := newWaiting(0)
	defer w.stop()
	settings, _ := readHostDeclaration(list)
	settings.program, settings.endpoint = f.host, modelHostName
	settings.engine = filepath.Join(f.tools, "llama-server.exe")
	settings.state = filepath.Join(f.tools, "state")
	var out bytes.Buffer
	if err := plan.write(declareHost(w, writer, list, settings, models, command, &bytes.Buffer{}, true, ""), &out); err != nil {
		t.Fatal(err)
	}
	var printed modelHostPlan
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("plan %s: %v", out.String(), err)
	}
	return printed.Steps
}

func stepOps(steps []modelHostPlanStep) []string {
	var ops []string
	for _, s := range steps {
		name := s.Name
		if s.Pinned != "" {
			if d, err := wire.DecodePinnedDeclaration([]byte(s.Pinned)); err == nil {
				name = d.Declaration.Name
			}
		}
		if s.Spec != "" {
			if spec, err := registration.DecodeRegistrationSpec([]byte(s.Spec)); err == nil && len(spec.Providers) == 1 {
				name = spec.Providers[0].Name
			}
		}
		ops = append(ops, s.Op+":"+name)
	}
	return ops
}

func residencyCount(arguments []string) int {
	count := 0
	for i := 0; i+1 < len(arguments); i++ {
		if arguments[i] == argResidency && arguments[i+1] == residencyEndpoint {
			count++
		}
	}
	return count
}

// listed is the list a runtime answers holding these declarations.
func listed(revision string, declarations ...wire.Declaration) wire.DeclarationList {
	list := wire.DeclarationList{Outcome: wire.DeclarationListOutcomePage, Revision: revision}
	for _, d := range declarations {
		list.Declarations = append(list.Declarations, wire.DeclarationState{Declaration: d})
	}
	return list
}

// Architect ruling R1 of 2026-11-24: a host plan on a folder with
// residencyd beside modelhostd declares residency ahead of modelhost with
// residency's serve line, and modelhost's serve line names it once. With no
// residencyd beside modelhostd, neither is written.
func TestModelHostPlanDeclaresResidencyBesideModelhostd(t *testing.T) {
	f := newResidencyPlanFixture(t)
	model := []hostedModel{{Name: "qwen3.6-35b-a3b", Store: "store", Object: "object"}}

	steps := f.plan("models host", listed("r1"), model)
	if ops := stepOps(steps); !slices.Equal(ops, []string{"register:" + modelHostName}) {
		t.Fatalf("with no residencyd the plan is %v", ops)
	}
	spec, _ := registration.DecodeRegistrationSpec([]byte(steps[0].Spec))
	if slices.Contains(spec.Providers[0].Arguments, argResidency) {
		t.Fatalf("a model host with no residencyd beside it names a lender: %q", spec.Providers[0].Arguments)
	}

	residencyd := f.write(residencyProgram)
	steps = f.plan("models host", listed("r1"), model)
	if ops := stepOps(steps); !slices.Equal(ops, []string{"declare:" + residencyName, "register:" + modelHostName}) {
		t.Fatalf("the plan is %v, want residency declared ahead of modelhost", ops)
	}
	pinned, err := wire.DecodePinnedDeclaration([]byte(steps[0].Pinned))
	if err != nil {
		t.Fatal(err)
	}
	residency := pinned.Declaration
	want := []string{"serve", "--endpoint", "residency", "--state", filepath.Join(f.tools, "state", "residency"), "--hold", "memory",
		"--hold", "card:0", "--borrower-program", f.host, "--borrower-program", f.pytorch}
	if !samePrograms(residency.Program, residencyd) || residency.Endpoint != residencyEndpoint ||
		!slices.Equal(residency.Contracts, []string{storageLoan}) || !slices.Equal(residency.Arguments, want) ||
		!slices.Equal(residency.Resources, []string{"card:0"}) ||
		residency.Activation != wire.ActivationOnDemand {
		t.Fatalf("residency's declaration %+v, want arguments %q", residency, want)
	}
	if field := validProviderDeclaration(declarationOf(residency)); field != "" {
		t.Fatalf("residency's declaration is invalid: %s", field)
	}
	spec, err = registration.DecodeRegistrationSpec([]byte(steps[1].Spec))
	if err != nil {
		t.Fatal(err)
	}
	host := spec.Providers[0].Arguments
	if residencyCount(host) != 1 {
		t.Fatalf("modelhost's serve line does not name residency once: %q", host)
	}

	// Read back and declared again: residency is unchanged, and modelhost's
	// line still names it once.
	declared := wire.Declaration{Name: modelHostName, Program: f.host, Arguments: host, Endpoint: modelHostName,
		Transport: wire.DeclarationTransportNative, Contracts: []string{}, Resources: []string{"card:0"}, Models: []string{},
		Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider}
	settings, _ := readHostDeclaration(listed("r2", declared))
	if slices.Contains(settings.passthrough, argResidency) {
		t.Fatalf("--residency is carried as a hand-made argument: %q", settings.passthrough)
	}
	steps = f.plan("models host", listed("r2", residency, declared), model)
	if ops := stepOps(steps); !slices.Equal(ops, []string{"register:" + modelHostName}) {
		t.Fatalf("declaring again plans %v", ops)
	}
	spec, _ = registration.DecodeRegistrationSpec([]byte(steps[0].Spec))
	if residencyCount(spec.Providers[0].Arguments) != 1 {
		t.Fatalf("a declaration written again names residency %d times", residencyCount(spec.Providers[0].Arguments))
	}
}

// `models unhost` of the last chat model keeps residency while pytorch stays
// declared; unhosting the last engine provider withdraws it.
func TestModelsUnhostWithdrawsResidencyWithTheLastEngineProvider(t *testing.T) {
	f := newResidencyPlanFixture(t)
	f.write(residencyProgram)
	model := []hostedModel{{Name: "qwen3.6-35b-a3b", Store: "store", Object: "object"}}
	steps := f.plan("models host", listed("r1"), model)
	pinned, err := wire.DecodePinnedDeclaration([]byte(steps[0].Pinned))
	if err != nil {
		t.Fatal(err)
	}
	residency := pinned.Declaration
	spec, err := registration.DecodeRegistrationSpec([]byte(steps[1].Spec))
	if err != nil {
		t.Fatal(err)
	}
	host := wire.Declaration{Name: modelHostName, Program: f.host, Arguments: spec.Providers[0].Arguments, Endpoint: modelHostName,
		Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@1"}, Resources: []string{"card:0"},
		Models: []string{model[0].Name}, Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider}
	python := filepath.Join(f.tools, "python.exe")
	pytorch := wire.Declaration{Name: pytorchName, Program: f.pytorch,
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--resource", "card:0", "--python", python, "--image-model", "set"},
		Endpoint:  pytorchName, Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/image@1"},
		Resources: []string{"card:0", "profile:image"}, Models: []string{"image:set"}, Activation: wire.ActivationOnDemand,
		Role: wire.DeclarationRoleProvider}

	steps = f.plan("models unhost", listed("r2", pytorch, residency, host), nil)
	if ops := stepOps(steps); slices.Contains(ops, "withdraw:"+residencyName) || !slices.Contains(ops, "withdraw:"+modelHostName) {
		t.Fatalf("unhosting modelhost while pytorch stays plans %v", ops)
	}
	steps = f.plan("models unhost", listed("r3", residency, host), nil)
	if ops := stepOps(steps); !slices.Equal(ops, []string{"withdraw:" + residencyName, "withdraw:" + modelHostName}) {
		t.Fatalf("unhosting the last engine provider plans %v", ops)
	}
}
