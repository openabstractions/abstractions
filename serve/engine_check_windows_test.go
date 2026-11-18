//go:build windows

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	resourceservice "github.com/openabstractions/abstraction-resource/go/service"
	rightswire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// buildEngineTemplate builds testdata/engine with build.bat and the
// vcvars64.bat named, and packs it with pack.py into a package folder. A
// missing fixture fails the test.
func buildEngineTemplate(t *testing.T, vcvars string) string {
	t.Helper()
	template, err := filepath.Abs(filepath.Join("testdata", "engine"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(template, "build.bat")); err != nil {
		t.Fatal(err)
	}
	flat, err := filepath.Abs(privateInput(t, "..", "openabstractions-flat"))
	if err != nil {
		t.Fatal(err)
	}
	// A public checkout may hold openabstractions-flat with other siblings only.
	privateInput(t, "..", "openabstractions-flat", "abstraction-identity", "cpp", "include", "abstraction", "ipc", "receiver.hpp")
	work := t.TempDir()
	built := filepath.Join(work, "built")
	bat := filepath.Join(work, "build.bat")
	script := fmt.Sprintf("@echo off\r\ncall \"%s\" \"%s\" \"%s\" \"%s\" || exit /b 1\r\n", filepath.Join(template, "build.bat"), vcvars, built, flat)
	if err := os.WriteFile(bat, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "cmd", "/c", bat).CombinedOutput(); err != nil {
		t.Fatalf("build.bat: %v\n%s", err, out)
	}
	pkg := filepath.Join(work, "package")
	if out, err := exec.CommandContext(ctx, "py", "-3.12", "-I", filepath.Join(template, "pack.py"), built, pkg).CombinedOutput(); err != nil {
		t.Fatalf("pack.py: %v\n%s", err, out)
	}
	return pkg
}

// Stage E1's acceptance (designs/0.9.0/engine-adoption.md §4; rulings 46.9,
// 47 and 48): the template's stand-in engine, built and packed, passes every
// case of the engine profile against the check's own isolated runtime, the
// yield included, in at most ten minutes from the build to the report. The
// cpu package's modelhostd holds memory there (FAC-R3). The person's runtime,
// named by ABSTRACTION_RUNTIME_ENDPOINT, reads no rule and no declaration of
// the check, and the check leaves no scratch folder.
func TestEngineCheckPassesTheTemplateAgainstARealRuntime(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	began := time.Now()
	pkg := buildEngineTemplate(t, vcvars)
	tools := buildEngineCheckTools(t, buildModelhostd(t))
	modelhostd := identity.CanonicalProgramPath(filepath.Join(filepath.Dir(tools), "modelhostd.exe"))
	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	temp := t.TempDir()
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	root, err := engineCheckScratchRoot()
	if err != nil {
		t.Fatal(err)
	}

	checked := time.Now()
	cmd := exec.Command(tools, "engine", "check", pkg, "--json")
	cmd.Env = append(os.Environ(), "TMP="+temp, "TEMP="+temp, "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
	var out, diagnostics strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	err = cmd.Run()
	elapsed, checking := time.Since(began), time.Since(checked)
	var report engineCheckOutput
	if jsonErr := json.Unmarshal([]byte(out.String()), &report); jsonErr != nil {
		t.Fatalf("engine check --json: %v (%v)\n%s\n%s", jsonErr, err, out.String(), diagnostics.String())
	}
	var lines strings.Builder
	if printErr := printEngineCheck(&lines, report); printErr != nil {
		t.Fatal(printErr)
	}
	t.Logf("engine check took %s; build, runtime start and check took %s\n%s%s", checking.Round(time.Millisecond), elapsed.Round(time.Millisecond), lines.String(), diagnostics.String())
	if err != nil {
		t.Errorf("engine check: %v", err)
	}
	want := []string{caseManifest, caseInstall, caseListing, "abstraction.inference/chat@3", "abstraction.inference/speech@1",
		caseYield, caseExit, caseSockets, caseLoans}
	if len(report.Cases) != len(want) {
		t.Fatalf("%d cases, want %d", len(report.Cases), len(want))
	}
	for i, c := range report.Cases {
		if c.Case != want[i] || c.Result != enginePass {
			t.Errorf("case %d: %s %s: %s; want %s PASS", i, c.Case, c.Result, c.Reason, want[i])
		}
	}
	if yield := report.Cases[5]; !strings.Contains(yield.Reason, "on memory") {
		t.Errorf("the cpu engine's yield did not run on memory: %s", yield.Reason)
	}
	if elapsed > engineCheckBudget {
		t.Errorf("the run took %s, beyond the %s target", elapsed, engineCheckBudget)
	}
	provider := engineCheckProvider("engine-template")
	if read := ruleOn(t, person.endpoint, identity.CanonicalProgramPath(filepath.Clean(tools)), inference.ActionComplete, inference.ResourceHost(provider)); read.Outcome != rightswire.RuleReadOutcomeUnknown {
		t.Errorf("the person's runtime holds the check's rule: %s %+v", read.Outcome, read.Record)
	}
	if read := ruleOn(t, person.endpoint, modelhostd, resourceservice.ActionHold, resourceMemory); read.Outcome != rightswire.RuleReadOutcomeUnknown {
		t.Errorf("the person's runtime holds modelhostd's memory rule: %s %+v", read.Outcome, read.Record)
	}
	if state := declarationState(t, person.endpoint, provider); state != nil {
		t.Errorf("the person's runtime lists %s: %+v", provider, state)
	}
	if left, err := os.ReadDir(root); err != nil || len(left) != 0 {
		t.Errorf("the check left its scratch folder: %v %v", left, err)
	}
}

// Stage E2 (designs/0.9.0/engine-adoption.md §4): OA's llama.cpp and
// stable-diffusion.cpp engine packages, built by adopters/llamacpp and
// adopters/sdcpp, serve chat@3 and image@1 through a real runtime over OA
// IPC alone. Each check runs the production path: the runtime starts
// modelhostd serve-package with the model's parts, modelhostd installs and
// proves the build and lends its parts, and the runtime's chat@3 and image@1
// reach the engine on its inherited endpoint; the image's bytes cross from
// the engine's content-reader@1 into the runtime. The engine's tree holds no
// TCP or UDP socket. OA_E2_LLAMA_PACKAGE and OA_E2_LLAMA_WEIGHTS name the
// llama.cpp package and a GGUF; OA_E2_SD_PACKAGE and OA_E2_SD_PARTS
// (role=path;role=path) the sd.cpp package and its model set.
func TestEngineCheckServesTheE2PackagesOverOAIPC(t *testing.T) {
	llama, weights := os.Getenv("OA_E2_LLAMA_PACKAGE"), os.Getenv("OA_E2_LLAMA_WEIGHTS")
	sd, sdParts := os.Getenv("OA_E2_SD_PACKAGE"), os.Getenv("OA_E2_SD_PARTS")
	if llama == "" && sd == "" {
		t.Skip("set OA_E2_LLAMA_PACKAGE with OA_E2_LLAMA_WEIGHTS, or OA_E2_SD_PACKAGE with OA_E2_SD_PARTS")
	}
	check, temp := e2Check(t)
	if llama != "" {
		check(llama, []string{"abstraction.inference/chat@3"}, "--part", "weights="+weights)
	}
	if sd != "" {
		var args []string
		for _, part := range strings.Split(sdParts, ";") {
			args = append(args, "--part", part)
		}
		check(sd, []string{imageContract}, append(args, "--option", "steps=2", "--option", "cfg-scale=1")...)
	}
	// The engine-control demo on this machine (ENGINE-CONTROL-DEMO): the
	// image engine, hosted by check under its own lease, takes the card
	// from the chat engine through the broker.
	if llama != "" && sd != "" {
		args := []string{"--part", "weights=" + weights, "--share", sd, "--share-option", "steps=2", "--share-option", "cfg-scale=1",
			"--evidence", filepath.Join(temp, "demo")}
		for _, part := range strings.Split(sdParts, ";") {
			args = append(args, "--share-part", part)
		}
		report := check(llama, []string{"abstraction.inference/chat@3"}, args...)
		if !slices.ContainsFunc(report.Cases, func(c engineCase) bool { return c.Case == caseShare && c.Result == enginePass }) {
			t.Errorf("the share case did not pass")
		}
	}
}

// e2Check builds engine check and modelhostd and starts the person's
// runtime; the check it returns runs engine check on one package and
// requires each named contract's case, and the profile's own, to pass.
func e2Check(t *testing.T) (func(pkg string, contracts []string, args ...string) engineCheckOutput, string) {
	t.Helper()
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	tools := buildEngineCheckTools(t, buildModelhostd(t))
	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	temp := t.TempDir()
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	return func(pkg string, contracts []string, args ...string) engineCheckOutput {
		t.Helper()
		cmd := exec.Command(tools, append([]string{"engine", "check", pkg, "--json", "--yield=false"}, args...)...)
		cmd.Env = append(os.Environ(), "TMP="+temp, "TEMP="+temp, "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
		var out, diagnostics strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &diagnostics
		err := cmd.Run()
		var report engineCheckOutput
		if jsonErr := json.Unmarshal([]byte(out.String()), &report); jsonErr != nil {
			t.Fatalf("engine check --json: %v (%v)\n%s\n%s", jsonErr, err, out.String(), diagnostics.String())
		}
		var lines strings.Builder
		if printErr := printEngineCheck(&lines, report); printErr != nil {
			t.Fatal(printErr)
		}
		t.Logf("%s\n%s", lines.String(), diagnostics.String())
		required := append([]string{caseManifest, caseInstall, caseListing, caseExit, caseSockets}, contracts...)
		for _, name := range required {
			i := slices.IndexFunc(report.Cases, func(c engineCase) bool { return c.Case == name })
			if i < 0 || report.Cases[i].Result != enginePass {
				t.Errorf("%s: %s did not pass: %+v", report.Engine, name, report.Cases)
			}
		}
		return report
	}, temp
}

// embed@1 over OA IPC: the runtime's embed@1 reaches the llama.cpp engine
// package on its inherited endpoint and answers one vector.
func TestEngineCheckEmbedsOverOAIPC(t *testing.T) {
	llama, weights := os.Getenv("OA_E2_LLAMA_PACKAGE"), os.Getenv("OA_E2_LLAMA_WEIGHTS")
	if llama == "" || weights == "" {
		t.Skip("set OA_E2_LLAMA_PACKAGE and OA_E2_LLAMA_WEIGHTS")
	}
	check, _ := e2Check(t)
	check(llama, []string{"abstraction.inference/embed@1"}, "--part", "weights="+weights)
}

// preload@1 over OA IPC: the runtime's preload@1 has the llama.cpp engine
// package load its model and evaluate a prefix.
func TestEngineCheckPreloadsOverOAIPC(t *testing.T) {
	llama, weights := os.Getenv("OA_E2_LLAMA_PACKAGE"), os.Getenv("OA_E2_LLAMA_WEIGHTS")
	if llama == "" || weights == "" {
		t.Skip("set OA_E2_LLAMA_PACKAGE and OA_E2_LLAMA_WEIGHTS")
	}
	check, _ := e2Check(t)
	check(llama, []string{"abstraction.inference/preload@1"}, "--part", "weights="+weights)
}

// video@1 over OA IPC: a video job of the runtime runs on the
// stable-diffusion.cpp engine package's video@1, and its bytes cross from
// the engine's content-reader@1 into the runtime. OA_E2_SD_VIDEO_PARTS
// (role=path;role=path) names a video model set.
func TestEngineCheckMakesAVideoOverOAIPC(t *testing.T) {
	sd, parts := os.Getenv("OA_E2_SD_PACKAGE"), os.Getenv("OA_E2_SD_VIDEO_PARTS")
	if sd == "" || parts == "" {
		t.Skip("set OA_E2_SD_PACKAGE and OA_E2_SD_VIDEO_PARTS")
	}
	check, _ := e2Check(t)
	var args []string
	for _, part := range strings.Split(parts, ";") {
		args = append(args, "--part", part)
	}
	check(sd, []string{"abstraction.inference/video@1"}, append(args, "--option", "steps=2", "--option", "cfg-scale=1")...)
}
