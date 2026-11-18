package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	"github.com/openabstractions/abstraction-storage/go/layout"
)

// packageProgram is the one program file of a package enginePackageFixture
// wrote.
func packageProgram(t *testing.T, pkg string) string {
	t.Helper()
	builds, err := filepath.Glob(filepath.Join(pkg, "*-*-cpu", "*"))
	if err != nil || len(builds) != 1 {
		t.Fatalf("the package's program: %v %v", builds, err)
	}
	return identity.CanonicalProgramPath(builds[0])
}

// directDeclaration declares program itself as a chat@3 provider, with args.
func directDeclaration(name, program string, args ...string) wire.Declaration {
	return wire.Declaration{Name: name, Program: program, Endpoint: name, Arguments: args,
		Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/chat@3"},
		Resources: []string{"profile:chat"}, Models: []string{name}, Activation: wire.ActivationOnDemand}
}

// linkFolder makes link name the folder target: a junction on Windows, a
// symbolic link elsewhere. The link goes before the temporary folders that
// hold it are removed.
func linkFolder(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J: %v %s", err, out)
		}
	} else if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		//unchecked: a link already gone leaves nothing to remove
		_ = os.Remove(link)
	})
}

// Architect ruling 48a.2: a declaration whose program lies in a folder
// holding an oa-engine.json is that package's, however it launches. On a
// person's runtime, Declare refuses it as forbidden with
// engine-package:by-path: the package's program itself, an interpreter whose
// script lies in the package, and a program reached through a link into the
// package folder. A declaration of that kind written into the state folder
// reads refused and is never launched. A program in no package folder keeps
// today's rules.
func TestAProgramInAnEnginePackageFolderIsRefusedOnAPersonsRuntime(t *testing.T) {
	pkg := enginePackageFixture(t, "direct-engine", "cpu")
	program := packageProgram(t, pkg)
	outside := fakeModelhostd(t)
	link := filepath.Join(t.TempDir(), "linked-build")
	linkFolder(t, filepath.Dir(program), link)
	linked := filepath.Join(link, filepath.Base(program))
	if _, err := os.Stat(linked); err != nil {
		t.Fatalf("the program through the link: %v", err)
	}

	options, _ := isolatedRuntime(t)
	// Initialize the policy on fresh state before adding a saved declaration.
	stop := startInferenceRuntime(t, options)
	stop()

	written := providerFile{Version: providerFileVersion, Source: declarationSourceOperator,
		Declaration: declarationOf(directDeclaration("written-direct", program))}
	data, err := json.Marshal(written)
	if err != nil {
		t.Fatal(err)
	}
	providers := filepath.Join(options.stateDir, providersDir)
	if err := os.MkdirAll(providers, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(providers, "written-direct.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	startInferenceRuntime(t, options)

	for _, c := range []struct {
		name string
		d    wire.Declaration
	}{
		{"the package's program", directDeclaration("direct-program", program)},
		{"an interpreter running the package's program", directDeclaration("interpreted-program", fakeInterpreter(t), "-u", program)},
		{"the package's program through a link", directDeclaration("linked-program", linked)},
	} {
		change := declareOnRuntime(t, options, c.d)
		if change.Outcome != wire.DeclarationEditOutcomeForbidden || change.Reason != enginePackageByPathReason {
			t.Errorf("Declare of %s: %s %q, want forbidden %q", c.name, change.Outcome, change.Reason, enginePackageByPathReason)
		}
		if state := declarationState(t, options.endpoint, c.d.Name); state != nil {
			t.Errorf("the refused declaration of %s is listed: %+v", c.name, state)
		}
	}
	if runtime.GOOS == "windows" {
		// A device spelling launches the same file; the check opens no
		// device path and refuses it.
		device := directDeclaration("device-program", `\\.\`+program)
		if change := declareOnRuntime(t, options, device); change.Outcome != wire.DeclarationEditOutcomeForbidden || change.Reason != enginePackageByPathReason {
			t.Errorf("Declare of the package's program by its device path: %s %q, want forbidden %q", change.Outcome, change.Reason, enginePackageByPathReason)
		}
	}
	state := declarationState(t, options.endpoint, "written-direct")
	if state == nil || state.Readiness != wire.DeclarationReadinessRefused || state.Why != enginePackageByPathReason {
		t.Fatalf("the direct declaration in the state folder reads %+v, want refused %q", state, enginePackageByPathReason)
	}
	change := declareOnRuntime(t, options, directDeclaration("outside-program", outside))
	if change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("Declare of a program in no package folder: %s %q", change.Outcome, change.Reason)
	}
	if state := declarationState(t, options.endpoint, "outside-program"); state == nil || state.Readiness == wire.DeclarationReadinessRefused {
		t.Fatalf("the program in no package folder reads %+v", state)
	}
}

// The folder check reads the program's folder and each parent up to the
// package's root, on the path as written and as the file system resolves it.
func TestInEnginePackageReadsEachParentAndTheResolvedPath(t *testing.T) {
	pkg := enginePackageFixture(t, "folder-engine", "cpu")
	program := packageProgram(t, pkg)
	outside := fakeModelhostd(t)
	link := filepath.Join(t.TempDir(), "linked-package")
	linkFolder(t, pkg, link)
	for _, c := range []struct {
		path string
		want bool
	}{
		{program, true},
		{filepath.Dir(program), true},
		{pkg, true},
		{filepath.Join(filepath.Dir(program), "not-yet-there", "engine"), true},
		{filepath.Join(link, filepath.Base(filepath.Dir(program)), filepath.Base(program)), true},
		{outside, false},
		{filepath.Dir(pkg), false},
		{"relative" + string(filepath.Separator) + "engine", false},
	} {
		got, err := inEnginePackage(c.path)
		if err != nil || got != c.want {
			t.Errorf("inEnginePackage(%s) = %v %v, want %v", c.path, got, err, c.want)
		}
	}
	// A name the file system refuses, such as a wildcard, reads as no
	// manifest there.
	if got, err := inEnginePackage(filepath.Join(filepath.Dir(outside), "*.gguf")); got || err != nil {
		t.Errorf("a wildcard outside any package: %v %v", got, err)
	}
	// A shared interpreter's arguments count, a script and an option's value
	// alike; another program's arguments are its data and do not.
	python := fakeInterpreter(t)
	for _, c := range []struct {
		program string
		args    []string
		want    bool
	}{
		{python, []string{"-u", program}, true},
		{python, []string{"--script=" + program}, true},
		{python, []string{"-u", filepath.Join(filepath.Dir(outside), "script.py")}, false},
		{outside, []string{"-u", program}, false},
		{outside, []string{"--model", filepath.Join(pkg, "model.gguf")}, false},
		{outside, []string{"--glob=" + filepath.Join(pkg, "*.gguf")}, false},
	} {
		d := declarationOf(directDeclaration("interpreted", c.program, c.args...))
		if got, err := d.byPathPackage(); got != c.want || err != nil {
			t.Errorf("%s %v: by path %v %v, want %v", filepath.Base(c.program), c.args, got, err, c.want)
		}
	}
}

// fakeInterpreter names a python on identity's reviewed list of shared
// interpreters, by its file name; it never runs.
func fakeInterpreter(t *testing.T) string {
	t.Helper()
	name := "python"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte("not python\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return identity.CanonicalProgramPath(filepath.Clean(path))
}

// A launch reads the program's folders again (architect ruling 48a.2): an
// oa-engine.json that appeared beside a declared program since refuses that
// launch, and once it is gone the next launch goes ahead.
func TestALaunchReadsTheProgramsFoldersAgain(t *testing.T) {
	program := fakeModelhostd(t)
	endpointFor := func(name string) (string, error) { return testPipe("oa-engine-launch", name), nil }
	p, err := openProvidersWith(t.TempDir(), false, func(error) {}, endpointFor, false)
	if err != nil {
		t.Fatal(err)
	}
	s := newProviderSupervisor(p, providerFile{Version: providerFileVersion, Source: declarationSourceOperator,
		Declaration: declarationOf(directDeclaration("moved-program", program))})
	if why := s.unavailableReason(); why != "" {
		t.Fatalf("the declaration reads unavailable before the manifest appears: %s", why)
	}
	manifest := filepath.Join(filepath.Dir(program), enginePackageManifest)
	trustedpathtest.WriteFile(t, manifest, []byte("{}"), 0o600)
	more, ready := s.launch(0)
	if state := s.state(); !more || ready || state.Readiness != wire.DeclarationReadinessRefused || state.Why != enginePackageByPathReason {
		t.Fatalf("the launch beside a manifest: more %v ready %v %s %q", more, ready, state.Readiness, state.Why)
	}
	trustedpathtest.Remove(t, manifest)
	// The program is no executable, so the next launch fails to start it;
	// it got past the folder check.
	s.launch(1)
	if state := s.state(); state.Readiness == wire.DeclarationReadinessRefused {
		t.Fatalf("the launch after the manifest went still reads %s %q", state.Readiness, state.Why)
	}
}

// Architect ruling 48a.1: --engine-check requires --isolated, takes no
// explicit listener, log file, gateway window, XPC namespace or extra
// operator, needs the isolated name its scratch folder gives, and refuses
// every endpoint name the installed runtime uses.
func TestEngineCheckFlagRefusesWhatTheInstalledRuntimeUses(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	t.Setenv("TMPDIR", temp)
	root, err := engineCheckScratchRoot()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(root, "0123456789abcdef0123", "runtime")
	// Each name is the same on every call, as an installed runtime's is.
	endpointFor := func(service string) (string, error) {
		return listen.Endpoint(fmt.Sprintf("oa-engine-guard-%d-%s", os.Getpid(), service)), nil
	}
	parse := func(installed func(string) (string, error), args ...string) error {
		_, err := parseRuntimeWithEndpoints(args, &strings.Builder{}, endpointFor, installed)
		return err
	}
	base := []string{"--isolated", "engine-check-0123456789", "--state-dir", state, "--engine-check"}
	if err := parse(endpointFor, base...); err != nil {
		t.Fatalf("the check's own runtime: %v", err)
	}
	if err := parse(endpointFor, "--state-dir", state, "--engine-check"); err == nil || !strings.Contains(err.Error(), "--isolated") {
		t.Errorf("--engine-check without --isolated: %v", err)
	}
	program := fakeModelhostd(t)
	for _, extra := range [][]string{
		{"--endpoint", explicitEndpoint(t, "runtime-v1")},
		{"--log-endpoint", explicitEndpoint(t, "logging-v1")},
		{"--config-endpoint", explicitEndpoint(t, "config-v1")},
		{"--jobs-endpoint", explicitEndpoint(t, "job-acceptance-v1")},
		{"--model-endpoint", explicitEndpoint(t, "model-v1")},
		{"--out", filepath.Join(temp, "records.jsonl")},
		{"--gateway", "127.0.0.1:41234"},
		{"--operator-program", program},
	} {
		err := parse(endpointFor, append(append([]string{}, base...), extra...)...)
		if err == nil || !strings.Contains(err.Error(), "--engine-check takes no "+extra[0]) {
			t.Errorf("--engine-check with %s: %v", extra[0], err)
		}
	}
	// A folder of the same shape outside the scratch root, and a junction or
	// link at the scratch folder, are refused.
	elsewhere := filepath.Join(temp, "elsewhere", engineCheckScratchName, "0123456789abcdef0123", "runtime")
	if err := parse(endpointFor, "--isolated", "engine-check-0123456789", "--state-dir", elsewhere, "--engine-check"); err == nil || !strings.Contains(err.Error(), "scratch folder in") {
		t.Errorf("--engine-check outside the scratch root: %v", err)
	}
	target := filepath.Join(temp, "linked-state")
	if err := os.MkdirAll(filepath.Join(target, "runtime"), 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(root, "abcdef0123456789abcd")
	linkFolder(t, target, linked)
	if err := parse(endpointFor, "--isolated", "engine-check-abcdef0123", "--state-dir", filepath.Join(linked, "runtime"), "--engine-check"); err == nil || !strings.Contains(err.Error(), "not a link or junction") {
		t.Errorf("--engine-check through a link at the scratch folder: %v", err)
	}
	other := []string{"--isolated", "engine-check-9876543210", "--state-dir", state, "--engine-check"}
	if err := parse(endpointFor, other...); err == nil || !strings.Contains(err.Error(), "engine-check-0123456789") {
		t.Errorf("--engine-check under another scratch folder's name: %v", err)
	}
	// An installed runtime whose names collide with the check's: each of
	// its listeners in turn answers with the name the check's runtime
	// would derive for its own runtime listener.
	own, err := endpointFor("engine-check-0123456789-runtime")
	if err != nil {
		t.Fatal(err)
	}
	for _, service := range []string{"runtime-v1", "rights-authorization-v1", "lend-v1"} {
		collide := func(s string) (string, error) {
			if s == service {
				return own, nil
			}
			return endpointFor(s)
		}
		_, err := parseRuntimeWithEndpoints(base, &strings.Builder{}, collide, collide)
		if err == nil || !strings.Contains(err.Error(), "an endpoint the installed runtime uses") {
			t.Errorf("an installed %s named as the check's runtime listener: %v", service, err)
		}
	}
}

// explicitEndpoint is a pipe or socket name of the installed runtime's form.
func explicitEndpoint(t *testing.T, service string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return testPipe("oa-engine-guard", service)
	}
	return filepath.Join(t.TempDir(), service+".sock")
}

// Architect ruling 48a.1: engine check's own runtime opens no platform
// credential store (its store reads none), composes no gateway window (the
// operator's gateway and standard-port methods read unavailable), no pairing
// and no messaging, and reads none of the installation's declarations.
// A runtime started the same way without --engine-check has each, so the
// comparison shows what the flag removes.
func TestEngineCheckRuntimeOpensNothingOfThePersons(t *testing.T) {
	tools, dir := newInstallationDir(t)
	bundled := "installed-provider"
	program := filepath.Join(tools, "installed-provider.exe")
	if err := os.WriteFile(program, []byte("not a provider\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeBundledDeclaration(t, dir, bundled, filepath.Base(program), bundled, nil)

	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	check, _ := isolatedRuntime(t)
	check.engineCheck = true
	startInferenceRuntime(t, check)

	ctx, cancel := runtimeTestContext(t, context.Background())
	defer cancel()
	for _, c := range []struct {
		name    string
		options runtimeFlags
		engine  bool
	}{{"the person's runtime", person, false}, {"engine check's runtime", check, true}} {
		t.Run(c.name, func(t *testing.T) {
			listed, diagnostics, err := runCredentials(t, "", append([]string{"list", "--endpoint", c.options.endpoint, "--json", "--timeout", "30s"}, runtimeProgramArgs(t)...)...)
			if err != nil {
				t.Fatalf("credentials list: %v %s", err, diagnostics)
			}
			var page struct{ Limits struct{ SecureStore string } }
			if err := json.Unmarshal([]byte(listed), &page); err != nil {
				t.Fatalf("credentials list: %v %s", err, listed)
			}
			if none := page.Limits.SecureStore == "none"; none != c.engine {
				t.Errorf("the credential store reads %q", page.Limits.SecureStore)
			}

			operator, err := fixtureMachine(t, c.options.endpoint).ResolveInferenceOperator(ctx, client.Requirements{})
			if err != nil {
				t.Fatal(err)
			}
			gateway, err := operator.WithContext(ctx).Gateway()
			if err != nil {
				t.Fatal(err)
			}
			ollama, err := operator.WithContext(ctx).Ollama()
			if err != nil {
				t.Fatal(err)
			}
			if c.engine {
				if gateway.Outcome != iwire.ListOutcomeUnavailable || ollama.Outcome != iwire.ListOutcomeUnavailable {
					t.Errorf("the gateway reads %s and the standard port %s, want unavailable", gateway.Outcome, ollama.Outcome)
				}
				// The setting has no window to apply to; it opens nothing.
				change, err := operator.WithContext(ctx).SetGateway(gateway.Revision, true, "127.0.0.1:41234")
				if err != nil || change.Outcome != iwire.EditOutcomeUnavailable {
					t.Errorf("SetGateway: %+v %v, want unavailable", change, err)
				}
			} else if gateway.Outcome != iwire.ListOutcomePage || ollama.Outcome != iwire.ListOutcomePage {
				t.Errorf("the gateway reads %s and the standard port %s, want a page", gateway.Outcome, ollama.Outcome)
			}

			for _, folder := range []string{"pairing", "messages"} {
				_, err := os.Lstat(filepath.Join(c.options.stateDir, folder))
				if absent := errors.Is(err, os.ErrNotExist); absent != c.engine {
					t.Errorf("the state folder's %s: %v", folder, err)
				}
			}
			if listed := declarationState(t, c.options.endpoint, bundled) != nil; listed == c.engine {
				t.Errorf("the installation's declaration listed: %v", listed)
			}
		})
	}
}

// Architect ruling 48a.1: on engine check's runtime the launcher is the one
// editor. The command line, this test process, is neither exempt when
// elevated nor asks the person there: its grant is forbidden and writes
// nothing. The launcher's own edit applies. On a person's runtime the same
// grants are exempt and pending (TestElevatedCommandLineIsExemptUntilTheSwitchIsOff,
// TestCommandLineGrantWaitsForThePerson).
func TestEngineCheckRuntimesLauncherIsItsOneEditor(t *testing.T) {
	var launcher, elevated atomic.Bool
	options := gatedRuntimeWith(t, func(o *runtimeFlags) {
		o.engineCheck = true
		o.composedRights = func(r *runtimeRights) {
			r.operatorDirect = func(*identity.Peer) bool { return launcher.Load() }
			r.peerElevated = func(*identity.Peer) bool { return elevated.Load() }
		}
	})
	program := fakeModelhostd(t)
	grant := append([]string{"grant", "--program", program, "--action", host.JobSubmitAction, "--resource", host.JobKindResource("download"), "--wait", "0s", "--endpoint", options.endpoint}, runtimeProgramArgs(t)...)
	read := func() string {
		reply, err := runRightsCommand(t, append([]string{"read", "--program", program, "--action", host.JobSubmitAction, "--resource", host.JobKindResource("download"), "--endpoint", options.endpoint}, runtimeProgramArgs(t)...)...)
		if err != nil && reply.Outcome != "unknown" {
			t.Fatalf("read the rule: %v %+v", err, reply)
		}
		return reply.Outcome
	}
	for _, up := range []bool{true, false} {
		elevated.Store(up)
		reply, err := runRightsCommand(t, grant...)
		if err == nil || reply.Outcome != "forbidden" || reply.Request != "" {
			t.Errorf("a grant by the command line (elevated %v): %v %+v, want forbidden", up, err, reply)
		}
		if got := read(); got != "unknown" {
			t.Fatalf("the refused grant left a rule: %s", got)
		}
	}
	launcher.Store(true)
	if reply, err := runRightsCommand(t, grant...); err != nil || reply.Outcome != "applied" {
		t.Fatalf("the launcher's grant: %v %+v", err, reply)
	}
	if got := read(); got != "found" {
		t.Fatalf("the launcher's grant reads %s", got)
	}
}

// A check started from a shell inside a packaged app says where to run it
// instead; other scratch faults keep their own words.
func TestEngineCheckInAPackagedShellSaysWhereToRunIt(t *testing.T) {
	packaged := scratchFault(&layout.Refusal{Reason: layout.VirtualizedProfile, Detail: "a packaged app's view"})
	if !strings.Contains(packaged.Error(), "Open Command Prompt or PowerShell from the Start menu") {
		t.Fatalf("the packaged shell's error: %v", packaged)
	}
	if other := scratchFault(errors.New("disk full")); strings.Contains(other.Error(), "Start menu") {
		t.Fatalf("another fault names the remedy: %v", other)
	}
}
