package main

import (
	"context"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// buildResidencyd builds the real model residency provider from this
// checkout.
func buildResidencyd(t *testing.T) string {
	t.Helper()
	name := residencyProgram
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	target := filepath.Join(t.TempDir(), name)
	module, err := filepath.Abs(privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelbridge", "go"))
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "-C", module, "build", "-buildvcs=false", "-o", target, "./cmd/residencyd")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build residencyd: %v\n%s", err, out)
	}
	return trustedpathtest.PlaceFile(t, target)
}

// Architect ruling R1 of 2026-11-24 (FAC-R8, KIT-MR15): a runtime holding a
// loan@1 lender's declaration launches it as soon as it serves, with no
// routed call, and reads it ready through abstraction.facade/endpoint@2
// Describe. The lender's program holds abstraction.resource/hold on memory.
func TestARuntimeStartsTheResidencyLenderAndReadsItReady(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	binary := buildResidencyd(t)
	borrower, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s"}
	state, home := t.TempDir(), t.TempDir()
	args := []string{"add", residencyName, "--program", binary, "--provider-endpoint", "residency-test", "--contract", storageLoan}
	for _, arg := range []string{"serve", "--endpoint", providerEndpointToken, "--state", filepath.Join(state, residencyName),
		"--hold", resourceMemory, "--borrower-program", borrower, "--home", home} {
		args = append(args, "--arg", arg)
	}
	if out, err := runProvider(t, append(args, endpoint...)...); err != nil {
		t.Fatalf("provider add: %v\n%s", err, out)
	}
	var reading fwire.DeclarationState
	eventuallyInTest(t, "residency launched with no routed call and read ready", func() bool {
		reading = providerStates(t, endpoint)[residencyName]
		return reading.Readiness == fwire.DeclarationReadinessReady
	})
	if len(reading.Described) == 0 || reading.Described[0].Contract != storageLoan {
		t.Fatalf("residency described %+v", reading.Described)
	}
	if info, err := os.Stat(filepath.Join(state, residencyName)); err != nil || !info.IsDir() {
		t.Fatalf("residencyd made no state folder: %v", err)
	}

	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	call, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	operator, err := fixtureMachine(t, options.endpoint).ResolveRightsOperator(call, client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	subject := rights.Subject{Account: account.Uid, Program: binary}
	eventuallyInTest(t, "the lender's memory hold rule", func() bool {
		read, err := operator.ReadRuleContext(call, subject, resourceservice.ActionHold, resourceMemory)
		return err == nil && read.Outcome.String() == "found" && read.Record.Rule.Permit && read.Record.Why == providerAddWhy
	})
}
