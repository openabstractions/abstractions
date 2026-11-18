//go:build windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/privatedir"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/plug/plugtest"
)

// The published 0.9.0 runtime registers modelhost from its installation's
// declarations folder, for modelhostd beside it. The update removes that
// program and places an engine package that declares modelhost. This
// runtime's start on the same state takes the registration over: one
// registration of modelhost, at the package's program, enabled, and none
// left for the removed program.
func TestPackageTakesOverModelHostRegisteredByNinetyZero(t *testing.T) {
	published := os.Getenv(pairedRuntimeVariable)
	if published == "" {
		t.Skip("SKIPPED, NOT PASSED: " + pairedRuntimeVariable + " names no published 0.9.0 runtime. This test must run once with it before the merge.")
	}
	self := testProgram(t)
	tools := t.TempDir()
	runtimeImage := filepath.Join(tools, "openabstractions.exe")
	copyProgram(t, published, runtimeImage)
	old := filepath.Join(tools, "modelhostd.exe")
	copyProgram(t, self, old)
	declarations := filepath.Join(tools, oasetup.InstallationDeclarationsDir)
	if err := os.Mkdir(declarations, 0o700); err != nil {
		t.Fatal(err)
	}
	// An inventory source registers without the Keep, so 0.9.0 asks the
	// person nothing.
	declared := registry3InventoryFile(modelHostName, "modelhostd.exe")
	registry3WriteLegacyRaw(t, declarations, declared)

	state := filepath.Join(t.TempDir(), "state")
	if err := privatedir.Make(state); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd, _, err := plugtest.StartRuntime(t.Context(), plugtest.RuntimeStart{
		Program: runtimeImage, Isolated: fmt.Sprintf("takeover-ninety-zero-%d-%d", os.Getpid(), ninetyZeroStarts.Add(1)), StateDir: state,
		Operator: self, Stderr: &stderr,
		Prepare: func(c *exec.Cmd) {
			c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
		},
	})
	if err != nil {
		t.Fatalf("0.9.0 did not start: %v\n%s", err, stderr.String())
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	}
	t.Cleanup(stop)
	// 0.9.0 adopts its installation's declarations during its start, which
	// StartRuntime waited for.
	if !stateNames(t, state, "modelhostd.exe") {
		t.Fatalf("0.9.0 wrote no registration of modelhostd:\n%s", stderr.String())
	}
	stop()

	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(declarations, modelHostName+".json")); err != nil {
		t.Fatal(err)
	}
	package_ := packageDeclaration(modelHostName, "llamacpp-provider.exe")
	package_.Declaration = declared.Declaration
	package_.Declaration.Program = "llamacpp-provider.exe"
	program := placePackage(t, tools, "llamacpp", self, package_)

	d := registration1459Directory(t, state)
	p := &runtimeProviders{dir: t.TempDir(), installation: declarations, disabledPath: filepath.Join(state, oasetup.DisabledDeclarationsFile), report: func(err error) { t.Log(err) },
		supervisors: map[string]*providerSupervisor{}, retiring: map[string]*providerSupervisor{}, changes: make(chan struct{})}
	p.registrationDirectory = func() *applicationDirectory { return d }
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, _ bool) bool { return identity.SamePathName(candidate, program) }
	withoutComponentRows(t, "modelhostd", "pytorchd")
	savedCheck := integrationMachineCheck
	t.Cleanup(func() { integrationMachineCheck = savedCheck })
	integrationMachineCheck = func(string) error { return nil }
	p.takeoverRules = func(context.Context, string, string, bool) error { return nil }

	before := registry3Programs(t, d)
	if len(before) != 1 || !identity.SamePathName(before[0], old) {
		t.Fatalf("0.9.0's registrations as this runtime reads them: %v", before)
	}
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: modelHostName}
	var holders []registration.Registration
	for _, row := range rows {
		if registrationHasFacet(row.Spec, facet) {
			holders = append(holders, row)
		}
	}
	if len(holders) != 1 || !identity.SamePathName(holders[0].Spec.Program, program) || holders[0].State != registration.StateEnabled {
		t.Fatalf("modelhost after the takeover: %+v", holders)
	}
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after, _ := programRegistrationNow(d, identity.NormalizeSubjectProgram(program)); after.Revision != holders[0].Revision {
		t.Fatalf("a second start rewrote the registration: %s then %s", holders[0].Revision, after.Revision)
	}
}

// stateNames reports whether a file under state names text.
func stateNames(t *testing.T, state, text string) bool {
	t.Helper()
	found := false
	needle, _ := json.Marshal(text)
	_ = filepath.WalkDir(state, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || found {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err == nil && (bytes.Contains(raw, []byte(text)) || bytes.Contains(raw, bytes.Trim(needle, `"`))) {
			found = strings.TrimSpace(path) != ""
			t.Log("0.9.0 names", text, "in", path)
		}
		return nil
	})
	return found
}
