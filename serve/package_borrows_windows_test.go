//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-storage/go/storeconfig"
)

// borrowInstallation is an installation in the folder of this test's own
// program, the runtime's program: the installed OpenAbstractions for
// llama.cpp package in its engines folder, the real residencyd beside the
// runtime, and residency's installation declaration with borrowers.
func borrowInstallation(t *testing.T, borrowers func(tools string) []string) (string, llamaPackage, string) {
	t.Helper()
	t.Cleanup(statetest.ProtectTemp())
	self := testProgram(t)
	tools := filepath.Dir(self)
	declarations := filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.MkdirAll(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(declarations); _ = os.RemoveAll(filepath.Join(tools, enginePackagesDir)) })
	saved := installationDeclarationPath
	installationDeclarationPath = func() (string, error) { return declarations, nil }
	t.Cleanup(func() { installationDeclarationPath = saved })

	built := buildResidencyd(t)
	lender := filepath.Join(tools, filepath.Base(built))
	raw, err := os.ReadFile(built)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lender, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(lender) })
	lender = identity.CanonicalProgramPath(lender)

	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	packageLoans = true
	t.Cleanup(func() { packageLoans = false })
	pkg := stageLlamaPackage(t, tools, packageWords)
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, pkg.program) }
	signedByRuntimeSigner(t, pkg.program, lender)
	imageIsOurs(t, true)

	if borrowers == nil {
		// The installation's declarations name no residency, as the
		// installer ships them: the runtime declares it.
		return tools, pkg, lender
	}
	args := []string{"serve", argEndpoint, providerEndpointToken, argState, filepath.Join(pkg.scratch, residencyName),
		argHoldResidency, resourceMemory, argConfig, filepath.Join(pkg.scratch, "stores.json"), "--home", pkg.scratch}
	for _, b := range borrowers(tools) {
		args = append(args, argBorrower, b)
	}
	f := providerFile{Version: providerFileVersion, Declaration: providerDeclaration{Name: residencyName, Program: lender, Arguments: args,
		Endpoint: "residency-borrow-test", Transport: transportNative, Contracts: []string{storageLoan}, Activation: "on_demand"}}
	encoded, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(declarations, residencyName+".json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return tools, pkg, lender
}

// commandLinesOf are the command lines of the running processes of program.
func commandLinesOf(t *testing.T, program string) []string {
	t.Helper()
	script := "Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -eq $env:OA_TEST_PROGRAM } | ForEach-Object { $_.CommandLine }"
	command := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	command.Env = append(os.Environ(), "OA_TEST_PROGRAM="+program)
	out, err := command.Output()
	if err != nil {
		t.Fatalf("process list: %v", err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// servesBorrowing starts the real runtime over the installation, waits for
// residency to read ready, and reads that residencyd lends to the package's
// program and to no program whose file is gone.
func servesBorrowing(t *testing.T, pkg llamaPackage, lender string, gone string) string {
	t.Helper()
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var logs, diagnostics strings.Builder
		logsErr := logsCommand([]string{"--endpoint", options.endpoint, "--timeout", "20s"}, &logs, &diagnostics)
		for _, line := range strings.Split(logs.String(), "\n") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "residen") || strings.Contains(lower, "loan") || strings.Contains(lower, "borrow") || strings.Contains(lower, "lend") || strings.Contains(lower, "digest") || strings.Contains(lower, "hash") || strings.Contains(lower, "inventory") {
				t.Log(line)
			}
		}
		t.Logf("logs: %v %s", logsErr, diagnostics.String())
	})
	awaitProviderState(t, options.endpoint, residencyName, "model residency", func(state fwire.DeclarationState, listed bool) (bool, string) {
		return listed && state.Readiness == fwire.DeclarationReadinessReady, ""
	})
	lines := commandLinesOf(t, lender)
	if len(lines) != 1 {
		t.Fatalf("residencyd runs %d times: %q", len(lines), lines)
	}
	if !strings.Contains(strings.ToLower(lines[0]), strings.ToLower(pkg.program)) {
		t.Fatalf("residencyd lends to no package program: %s", lines[0])
	}
	if gone != "" && strings.Contains(strings.ToLower(lines[0]), strings.ToLower(gone)) {
		t.Fatalf("residencyd lends to a program whose file is gone: %s", lines[0])
	}
	return options.endpoint
}

// TestAFreshPackageInstallLendsToThePackageProvider: a fresh installation
// whose model host is the installed package and whose declarations name no
// residency, as the installer ships them. The runtime launches residency lending to the package's
// program, and the package's provider answers a turn beside it.
func TestAFreshPackageInstallLendsToThePackageProvider(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	_, pkg, lender := borrowInstallation(t, nil)
	endpoint := servesBorrowing(t, pkg, lender, "")
	packageAnswers(t, endpoint, pkg.model)
}

// TestAnUpdatedResidencyLineLendsToThePackageProvider: residency's line as
// 0.9.0 and 0.9.1-preview.24 wrote it names tools\modelhostd.exe, a file the
// update removed. The runtime launches residency lending to the package's
// program in its place.
func TestAnUpdatedResidencyLineLendsToThePackageProvider(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	var gone string
	_, pkg, lender := borrowInstallation(t, func(tools string) []string {
		gone = filepath.Join(tools, "modelhostd.exe")
		return []string{gone}
	})
	endpoint := servesBorrowing(t, pkg, lender, gone)
	packageAnswers(t, endpoint, pkg.model)
}

// TestAPackageRegisteredAfterResidencyStartsTakesItsLoans: the update from
// 0.9.1-preview.24 on the person's PC. Residency's line names only the
// removed tools\modelhostd.exe, and the package's registration lands after
// residency's first launch. With no restart, residency starts again lending
// to the package's program, and the package answers a turn.
func TestAPackageRegisteredAfterResidencyStartsTakesItsLoans(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	var gone string
	_, pkg, lender := borrowInstallation(t, func(tools string) []string {
		gone = filepath.Join(tools, "modelhostd.exe")
		return []string{gone}
	})
	declaration := filepath.Join(pkg.root, packageDeclarationFile)
	held := declaration + ".held"
	if err := os.Rename(declaration, held); err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	awaitProviderState(t, options.endpoint, residencyName, "model residency", func(state fwire.DeclarationState, listed bool) (bool, string) {
		return listed && state.Readiness == fwire.DeclarationReadinessReady, ""
	})
	if lines := commandLinesOf(t, lender); len(lines) != 1 || strings.Contains(strings.ToLower(lines[0]), strings.ToLower(pkg.program)) {
		t.Fatalf("residency's first launch: %q", lines)
	}
	if err := os.Rename(held, declaration); err != nil {
		t.Fatal(err)
	}
	for {
		lines := commandLinesOf(t, lender)
		if len(lines) == 1 && strings.Contains(strings.ToLower(lines[0]), strings.ToLower(pkg.program)) {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatalf("residency never lent to the package registered after it: %q", lines)
		case <-time.After(boxQuestionPoll):
		}
	}
	packageAnswers(t, options.endpoint, pkg.model)
}

// TestHostingBesideTheInstallationsResidencyPlansNoResidencyEdit: on an
// installation whose declarations name no residency, the runtime declares
// it and names its borrowers at launch. Hosting a model with the installed
// llama.cpp package plans no edit of that residency, and `models host`
// itself succeeds.
func TestHostingBesideTheInstallationsResidencyPlansNoResidencyEdit(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	_, pkg, lender := borrowInstallation(t, nil)
	endpoint := servesBorrowing(t, pkg, lender, "")
	addListedInventorySource(t, endpoint, pkg)
	object := pkg.store + "/" + pkg.object
	var plan, diagnostics strings.Builder
	if err := modelsHostCommand("models host", []string{"--plan", "--endpoint", endpoint, object}, &plan, &diagnostics); err != nil {
		t.Fatalf("models host --plan: %v\n%s", err, diagnostics.String())
	}
	if strings.Contains(plan.String(), `"`+residencyName+`"`) {
		t.Fatalf("the plan edits the installation's residency: %s", plan.String())
	}
	var output strings.Builder
	diagnostics.Reset()
	if err := modelsHostCommand("models host", []string{"--endpoint", endpoint, object}, &output, &diagnostics); err != nil {
		t.Fatalf("models host: %v\n%s", err, diagnostics.String())
	}
}

// installedInventory places the real inventoryd beside the runtime with the
// installation's local-stores declaration reading pkg's store, as Setup
// installs it.
func installedInventory(t *testing.T, tools string, pkg llamaPackage) {
	t.Helper()
	raw, err := os.ReadFile(buildLocalStoresInventoryd(t))
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(tools, "inventoryd.exe")
	if err := os.WriteFile(program, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(program) })
	program = identity.CanonicalProgramPath(program)
	// The OpenAbstractions signer signs Setup's inventoryd.
	signed := standingSameSigner
	t.Cleanup(func() { standingSameSigner = signed })
	standingSameSigner = func(candidate string) bool { return identity.SamePathName(candidate, program) || signed(candidate) }
	spec := registration.RegistrationSpec{Program: identity.CanonicalProgramPath(program), Providers: []registration.ProviderFacet{{
		Name: "local-stores", Arguments: []string{"serve", argEndpoint, providerEndpointToken, argConfig, filepath.Join(pkg.scratch, "stores.json")},
		Endpoint: fmt.Sprintf("borrow-inventory-%d", os.Getpid()), Services: []string{storageInventorySource},
		Resources: []string{"store:" + pkg.store}, Activation: registration.ActivationOnDemand}}}
	encoded := registration.EncodeRegistrationSpec(&spec)
	if err := os.WriteFile(filepath.Join(tools, oasetup.InstallationDeclarationsDir, "local-stores.json"), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

// residentLoad is how the model host loaded model, as the router's
// residents say: oa for a loan, engine with its reason for a file read.
func residentLoad(t *testing.T, endpoint, model string) (string, string) {
	t.Helper()
	by, reason, ok := residentLoadNow(t, endpoint, model)
	if !ok {
		t.Fatalf("no host holds %s loaded: %s", model, reason)
	}
	return by, reason
}

// residentLoadNow is residentLoad that reads false while no host holds
// model, with the hosts it read as its reason.
func residentLoadNow(t *testing.T, endpoint, model string) (string, string, bool) {
	t.Helper()
	routes, err := client.New(endpoint).ResolveRouter(t.Context(), client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := routes.WithContext(t.Context()).Hosts(true)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range hosts.Hosts {
		for _, m := range host.Residents {
			if m.Model == model {
				return m.LoadedBy, m.LoadReason, true
			}
		}
	}
	return "", fmt.Sprintf("%+v", hosts.Hosts), false
}

// TestAnInstalledPackageBorrowsItsModel: a fresh installation with the
// installed llama.cpp package, Setup's inventory source and no residency
// line. The model's file has no recorded digest: the first load reads it at
// once and the inventory hashes it beside the load. A later load of the
// package's provider borrows the model from residency.
func TestAnInstalledPackageBorrowsItsModel(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	tools, pkg, lender := borrowInstallation(t, nil)
	installedInventory(t, tools, pkg)
	t.Cleanup(func() {
		if t.Failed() {
			record := storeconfig.DigestRecordPath(runtime.GOOS, "", os.Getenv)
			raw, err := os.ReadFile(record)
			t.Logf("digest record %s: %v %s", record, err, raw)
		}
	})
	endpoint := servesBorrowing(t, pkg, lender, "")
	packageAnswers(t, endpoint, pkg.model)
	if by, _ := residentLoad(t, endpoint, pkg.model); by != "engine" {
		t.Fatalf("the first load of an unhashed model read %q", by)
	}
	// The loop ends before the test's deadline, so a failure carries the
	// runtime's borrow lines.
	ctx, stop := testWaitContext(t, t.Context())
	defer stop()
	for {
		stopEngines(t, pkg.program)
		packageAnswers(t, endpoint, pkg.model)
		by, reason, held := residentLoadNow(t, endpoint, pkg.model)
		if held && by == "oa" {
			return
		}
		t.Logf("a later load read %q: %s", by, reason)
		select {
		case <-ctx.Done():
			t.Fatalf("no later load borrowed the model; the last read %q: %s", by, reason)
		case <-time.After(boxQuestionPoll):
		}
	}
}

// stopEngines stops, by process id, the engine processes that the running
// program started, so the next turn loads the model again.
func stopEngines(t *testing.T, program string) {
	t.Helper()
	script := "$parents = @(Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -eq $env:OA_TEST_PROGRAM } | ForEach-Object { $_.ProcessId }); " +
		"Get-CimInstance Win32_Process | Where-Object { $parents -contains $_.ParentProcessId -and $_.Name -eq 'llama-server.exe' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force }"
	command := exec.CommandContext(t.Context(), "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	command.Env = append(os.Environ(), "OA_TEST_PROGRAM="+program)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("stop the engine: %v\n%s", err, out)
	}
}
