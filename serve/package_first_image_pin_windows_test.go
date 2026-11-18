//go:build windows

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
)

// TestAnUnsignedPackageWithoutStandingKeepsTheImageItWasRegisteredWith
// starts the real runtime over an installed llama.cpp package whose unsigned
// program has no standing, as when the engines folder's owners cannot be
// proved. The installation pass registers it waiting for the person, with
// the image it read; the unchanged file never reads as changed.
func TestAnUnsignedPackageWithoutStandingKeepsTheImageItWasRegisteredWith(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	pkg := stageLlamaPackage(t, tools, packageWords)
	standingInstallFolders = func() []string { return []string{tools} }
	standingUserInstallFolder = func() string { return "" }
	standingPackageImage = func(string, bool) bool { return false }
	imageIsOurs(t, false)

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	awaitProviderState(t, options.endpoint, modelHostName, "the package's registration", func(state fwire.DeclarationState, listed bool) (bool, string) {
		return listed, ""
	})
	record := func() (verification, reason, pin string, found bool) {
		return programRecord(options.stateDir, pkg.program)
	}
	waitUntil(t, "the package's program record", func() bool { _, _, _, found := record(); return found })
	// A later pass reads the same file again.
	waitUntil(t, "a reading after the first", func() bool {
		verification, _, pin, _ := record()
		return verification == "changed" || pin != "" && verification != ""
	})
	verification, reason, pin, _ := record()
	if verification == "changed" || pin == "" {
		t.Fatalf("the unchanged package program reads %s (%s), pin %q", verification, reason, pin)
	}
	if strings.Contains(reason, "unpinned") {
		t.Fatal(reason)
	}
	var output, diagnostics strings.Builder
	if err := questionsCommand([]string{"pending", "--json", "--endpoint", options.endpoint}, &output, &diagnostics); err != nil {
		t.Fatal(err, diagnostics.String())
	}
	t.Log(output.String())
	if strings.Contains(output.String(), "Keep allowing") {
		t.Fatalf("a program that never changed is asked as changed: %s", output.String())
	}
}

// programRecord reads the registration record of program under stateDir.
func programRecord(stateDir, program string) (verification, reason, pin string, found bool) {
	files, _ := filepath.Glob(filepath.Join(stateDir, "applications-v3", "registrations", "*.json"))
	more, _ := filepath.Glob(filepath.Join(stateDir, "*", "applications-v3", "registrations", "*.json"))
	for _, file := range append(files, more...) {
		raw, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var v struct {
			Registration struct {
				Spec struct {
					Program string `json:"program"`
				} `json:"spec"`
				Verification       string `json:"verification"`
				VerificationReason string `json:"verification_reason"`
			} `json:"registration"`
			Image struct {
				ImageSHA256 string `json:"image_sha256"`
			} `json:"image"`
		}
		if json.Unmarshal(raw, &v) == nil && identity.SamePathName(v.Registration.Spec.Program, program) {
			return v.Registration.Verification, v.Registration.VerificationReason, v.Image.ImageSHA256, true
		}
	}
	return "", "", "", false
}

// TestAnUnsignedDeclaredProgramWithoutStandingWaitsForThePerson starts the
// real runtime over a declarations folder that names an unsigned program
// which is no engine and belongs to no engine package. No Keep waits for
// such a program, so it takes no pin and stays off until its review.
func TestAnUnsignedDeclaredProgramWithoutStandingWaitsForThePerson(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	tools, declarations := newInstallationDir(t)
	savedMachine, savedUser := standingInstallFolders, standingUserInstallFolder
	t.Cleanup(func() { standingInstallFolders, standingUserInstallFolder = savedMachine, savedUser })
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return "" }
	imageIsOurs(t, false)

	source := filepath.Join(t.TempDir(), "main.go")
	if err := os.WriteFile(source, []byte("package main\n\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(tools, "stranger.exe")
	if out, err := exec.CommandContext(t.Context(), "go", "build", "-o", program, source).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	raw, err := json.Marshal(providerFile{Version: providerFileVersion, Declaration: providerDeclaration{
		Name: "stranger", Program: "stranger.exe", Endpoint: "runtime-stranger-" + filepath.Base(tools), Transport: transportNative,
		Contracts: []string{"stranger.example/echo@1"}, Activation: "on_demand",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(declarations, "stranger.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	awaitProviderState(t, options.endpoint, "stranger", "the program waits for its review", func(state fwire.DeclarationState, listed bool) (bool, string) {
		if listed && state.Readiness == fwire.DeclarationReadinessIdle {
			verification, _, pin, _ := programRecord(options.stateDir, program)
			return false, "ready to start, " + verification + ", pin " + pin
		}
		return listed && state.Readiness == fwire.DeclarationReadinessDisabled, ""
	})
}
