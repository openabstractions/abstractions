package main

import (
	"bytes"
	"encoding/json"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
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
	f.host, f.pytorch = f.write(modelHostProgram), f.write("pytorchd")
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
		"--hold", "card:0", "--borrower-program", f.host}
	if !oasetup.SamePrograms(residency.Program, residencyd) || residency.Endpoint != residencyEndpoint ||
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

// `models unhost` of the last chat model keeps residency while another
// borrower stays declared; unhosting the last one withdraws it.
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
	pytorch := wire.Declaration{Name: pytorchTestName, Program: f.pytorch,
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--resource", "card:0", "--python", python, "--image-model", "set"},
		Endpoint:  pytorchTestName, Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/image@1", contentReaderContract},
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

// Residency lends to the model host and to every registered native provider
// whose declaration serves content-reader@1, as the Diffusers Image
// package's pytorch does; another provider is no borrower, whatever its
// program or name.
func TestResidencyBorrowersFromRegistrations(t *testing.T) {
	f := newResidencyPlanFixture(t)
	f.write(residencyProgram)
	reader, other := f.write("reader"), f.write("other")
	native := func(name, program string, contracts ...string) wire.Declaration {
		return wire.Declaration{Name: name, Program: program, Arguments: []string{"serve"}, Endpoint: name, Transport: wire.DeclarationTransportNative,
			Contracts: contracts, Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider}
	}
	list := listed("r1", native("reader-image", reader, "abstraction.inference/image@1", contentReaderContract),
		native("other-image", other, "abstraction.inference/image@1"), native(pytorchTestName, f.pytorch, "abstraction.inference/video@1", contentReaderContract))
	if got, want := residencyBorrowers(list, f.host), []string{f.host, reader, f.pytorch}; !slices.Equal(got, want) {
		t.Fatalf("borrowers %q, want %q", got, want)
	}
	steps := f.plan("models host", list, []hostedModel{{Name: "m", Store: "store", Object: "object"}})
	pinned, err := wire.DecodePinnedDeclaration([]byte(steps[0].Pinned))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--borrower-program", f.host, "--borrower-program", reader, "--borrower-program", f.pytorch}
	if args := pinned.Declaration.Arguments; slices.Contains(args, other) || !slices.Equal(args[9:15], want) {
		t.Fatalf("residency's line %q, want borrowers %q", args, want)
	}
	// provider add names a new reader after the last borrower, once.
	line := pinned.Declaration.Arguments
	added := withBorrower(line, other)
	if !slices.Equal(added[9:17], append(want, "--borrower-program", other)) || len(withBorrower(added, other)) != len(added) {
		t.Fatalf("a new borrower gives %q", added)
	}
}

// Residency lends only to engine programs in the tools folder of the model
// host and residencyd: a shared interpreter there and a reader elsewhere stay
// out, and residencyd accepts the list. Without a model host the folder is
// residencyd's.
func TestResidencyLendsOnlyToInstalledEnginePrograms(t *testing.T) {
	f := newResidencyPlanFixture(t)
	lender := f.write(residencyProgram)
	python, reader := f.write("python"), f.write("reader")
	outside := filepath.Join(t.TempDir(), filepath.Base(reader))
	if err := os.WriteFile(outside, []byte("fixture program"), 0o755); err != nil {
		t.Fatal(err)
	}
	native := func(name, program string, contracts ...string) wire.Declaration {
		return wire.Declaration{Name: name, Program: program, Arguments: []string{"serve"}, Endpoint: name, Transport: wire.DeclarationTransportNative,
			Contracts: contracts, Activation: wire.ActivationOnDemand, Role: wire.DeclarationRoleProvider}
	}
	list := listed("r1", native(residencyName, lender, storageLoan), native("py-image", python, contentReaderContract),
		native("outside-image", outside, contentReaderContract), native("reader-image", reader, contentReaderContract))
	got := residencyBorrowers(list, f.host)
	if want := []string{f.host, reader}; !slices.Equal(got, want) {
		t.Fatalf("borrowers %q, want %q", got, want)
	}
	if _, err := residency.EngineProviders(got...); err != nil {
		t.Fatalf("residencyd refuses the borrowers: %v", err)
	}
	if got, want := residencyBorrowers(list, ""), []string{reader}; !slices.Equal(got, want) {
		t.Fatalf("borrowers without a model host %q, want %q", got, want)
	}
}

// The dropped-words log line names the flags a model host line loses and
// none of their values.
func TestDroppedWordsLogNamesFlagsAlone(t *testing.T) {
	got := droppedFlagNames([]string{"--torch-python", `C:\Users\someone\py\python.exe`, "--video-kind", "torch", "--torch-python", "x"})
	if want := []string{"--torch-python", "--video-kind"}; !slices.Equal(got, want) {
		t.Fatalf("flags %q, want %q", got, want)
	}
}

// pytorchTestName is the declaration name 0.9.0's models host wrote for
// pytorchd.
const pytorchTestName = "pytorch"
