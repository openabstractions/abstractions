package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// buildEngineCheckTools builds this checkout's openabstractions into a folder
// of its own and puts modelhostd beside it, as an installation holds them:
// engine check starts its runtime from its own program and declares the
// modelhostd beside it.
func buildEngineCheckTools(t *testing.T, modelhostd string) string {
	t.Helper()
	dir := t.TempDir()
	exe, host := programFileName("openabstractions.exe"), programFileName("modelhostd.exe")
	target := filepath.Join(dir, exe)
	module, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	build := exec.Command("go", "-C", module, "build", "-buildvcs=false", "-o", target, ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build openabstractions: %v\n%s", err, out)
	}
	data, err := os.ReadFile(modelhostd)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, host), data, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(trustedpathtest.PlaceTree(t, dir), exe)
}

// storedPolicyRule is one rule of a runtime's rights/decisions.json.
type storedPolicyRule struct {
	Subject                        struct{ Account, Program string }
	Action, Resource, Why, Expires string
	Permit                         bool
}

func storedPolicyRules(t *testing.T, state string) []storedPolicyRule {
	t.Helper()
	rules, err := readPolicyRules(state)
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func readPolicyRules(state string) ([]storedPolicyRule, error) {
	data, err := os.ReadFile(filepath.Join(state, "rights", "decisions.json"))
	if err != nil {
		return nil, err
	}
	var policy struct{ Rules []storedPolicyRule }
	err = json.Unmarshal(data, &policy)
	return policy.Rules, err
}

func holdsRule(rules []storedPolicyRule, program, action, resource, why string) bool {
	for _, r := range rules {
		if identity.SameSubjectProgram(r.Subject.Program, program) && r.Action == action && r.Resource == resource && r.Permit && r.Why == why && r.Expires == "" {
			return true
		}
	}
	return false
}

// A check killed between its grants and its cleanup leaves no rule
// anywhere (architect ruling 48.1). The check, this checkout's
// openabstractions with modelhostd beside it, writes its rules in its own
// isolated runtime and declares the package there, where that runtime writes
// modelhostd's hold on memory for the cpu package (FAC-R3). Killed once the
// declaration exists, its runtime ends with it, the person's runtime, named
// by ABSTRACTION_RUNTIME_ENDPOINT, reads no rule and no declaration of it,
// and the next check's sweep removes the scratch folder with every rule the
// check wrote.
func TestEngineCheckKilledAfterItsGrantsLeavesNoRule(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	fake := modelhostdStandIn(t)
	tools := buildEngineCheckTools(t, fake)
	modelhostd := identity.CanonicalProgramPath(filepath.Join(filepath.Dir(tools), filepath.Base(fake)))
	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	pkg := enginePackageFixture(t, "cpu-engine", "cpu")
	temp := filepath.Join(t.TempDir(), "temp")
	if err := os.Mkdir(temp, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	t.Setenv("TMPDIR", temp)
	root, err := engineCheckScratchRoot()
	if err != nil {
		t.Fatal(err)
	}
	provider := engineCheckProvider("cpu-engine")

	cmd := exec.Command(tools, "engine", "check", pkg, "--json", "--timeout", "5m")
	cmd.Env = append(os.Environ(), "TMP="+temp, "TEMP="+temp, "TMPDIR="+temp, "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() {
		//unchecked: the test reads the exit through ended
		_ = cmd.Wait()
		close(ended)
	}()
	t.Cleanup(func() {
		//unchecked: the check may already be gone
		_ = cmd.Process.Kill()
		<-ended
	})

	// The runtime writes modelhostd's hold at the Declare that follows the
	// check's grants.
	self := identity.CanonicalProgramPath(filepath.Clean(tools))
	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	personUntouched := func() {
		t.Helper()
		for _, rule := range []struct{ program, action, resource string }{
			{self, inference.ActionComplete, inference.ResourceHost(provider)},
			{modelhostd, resourceservice.ActionHold, resourceMemory},
		} {
			if read := ruleOn(t, person.endpoint, rule.program, rule.action, rule.resource); read.Outcome != rightswire.RuleReadOutcomeUnknown {
				t.Errorf("the person's runtime: %s on %s for %s reads %s %+v", rule.action, rule.resource, rule.program, read.Outcome, read.Record)
			}
		}
		if state := declarationState(t, person.endpoint, provider); state != nil {
			t.Errorf("the person's runtime lists %s: %+v", provider, state)
		}
		for _, r := range storedPolicyRules(t, person.stateDir) {
			if r.Why == engineCheckWhy || strings.Contains(r.Resource, provider) || identity.SameSubjectProgram(r.Subject.Program, self) {
				t.Errorf("the person's policy holds the check's rule %+v", r)
			}
		}
	}
	// On macOS the check's runtime listens on AF_UNIX, where its callers are
	// proven to pid at most: the check ends with that refusal, in one plain
	// sentence first, and leaves nothing of the person's and no scratch folder.
	if runtime.GOOS == "darwin" {
		select {
		case <-ended:
		case <-ctx.Done():
			t.Fatalf("the check did not end before the test's deadline:\n%s", out.String())
		}
		if text := out.String(); !strings.Contains(text, "This version of OpenAbstractions can't check engine packages on a Mac.") || !strings.Contains(text, `proven only at "pid"`) {
			t.Fatalf("the check's refusal names no pid proof:\n%s", text)
		}
		personUntouched()
		left, err := os.ReadDir(root)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		for _, entry := range left {
			t.Errorf("the check left %s", entry.Name())
		}
		return
	}
	var scratch string
	for ; scratch == ""; time.Sleep(10 * time.Millisecond) {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			state := filepath.Join(root, e.Name(), "runtime")
			if rules, err := readPolicyRules(state); err == nil && holdsRule(rules, modelhostd, resourceservice.ActionHold, resourceMemory, providerAddWhy) {
				scratch = filepath.Join(root, e.Name())
			}
		}
		select {
		case <-ended:
			t.Fatalf("the check ended before it declared the package:\n%s", out.String())
		default:
		}
		if ctx.Err() != nil {
			t.Fatalf("the check declared nothing before the test's deadline:\n%s", out.String())
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-ended
	state := filepath.Join(scratch, "runtime")
	if _, err := os.Stat(state); err != nil {
		t.Fatalf("the check removed its runtime's state before it was killed (%v); the kill came after its cleanup:\n%s", err, out.String())
	}

	// The check's own runtime held its rules and modelhostd's hold.
	rules := storedPolicyRules(t, state)
	for _, want := range []struct{ program, action, resource, why string }{
		{self, inference.ActionComplete, inference.ResourceHost(provider), engineCheckWhy},
		{modelhostd, resourceservice.ActionHold, resourceMemory, providerAddWhy},
	} {
		if !holdsRule(rules, want.program, want.action, want.resource, want.why) {
			t.Errorf("the check's runtime holds no permit %s on %s for %s with why %q and no expiry: %+v", want.action, want.resource, want.program, want.why, rules)
		}
	}

	// The person's runtime never saw the check.
	personUntouched()

	// The killed check's runtime ends, and the next check's sweep removes
	// its scratch folder.
	for {
		sweepEngineCheckScratch(ctx, root, func(err error) { t.Log(err) })
		_, err := os.Lstat(scratch)
		if errors.Is(err, os.ErrNotExist) {
			break
		}
		if ctx.Err() != nil {
			t.Fatalf("the killed check's scratch folder %s is still there (%v; its runtime serving: %v)", scratch, err, runtimeServes(context.Background(), state))
		}
		time.Sleep(500 * time.Millisecond)
	}
	left, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range left {
		t.Errorf("the sweep left %s", entry.Name())
	}
}

// checkPackageStandIn makes the test binary answer as modelhostd's
// check-package: the package opens. engine check runs it before any runtime
// starts.
func checkPackageStandIn() {
	if len(os.Args) > 1 && os.Args[1] == "check-package" {
		os.Exit(0)
	}
}

// modelhostdStandIn is the test binary under modelhostd's name, a program the
// system starts, which answers check-package through checkPackageStandIn.
func modelhostdStandIn(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	name := programFileName("modelhostd.exe")
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatal(err)
	}
	return identity.CanonicalProgramPath(filepath.Clean(trustedpathtest.PlaceFile(t, path)))
}
