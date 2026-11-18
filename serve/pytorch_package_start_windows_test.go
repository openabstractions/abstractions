//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	iwire "github.com/openabstractions/abstraction-inference/go/client"
)

// seedNinetyZeroPyTorch writes 0.9.0's record of tools\pytorchd.exe into the
// runtime's state, with its tools folder at tools, the runtime program at
// runtime and the account's folders under home.
func seedNinetyZeroPyTorch(t *testing.T, state, tools, runtime, home string) registration.Registration {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "package-takeover", "pytorch-0.9.0.json"))
	if err != nil {
		t.Fatal(err)
	}
	escape := func(s string) string { return strings.ReplaceAll(s, `\`, `\\`) }
	text := strings.ReplaceAll(string(raw), escape(`{tools_json}\openabstractions.exe`), escape(runtime))
	text = strings.ReplaceAll(text, "{tools_json}", escape(tools))
	text = strings.ReplaceAll(text, escape(`C:\Users\person\AppData\Local`), escape(home))
	var compact bytes.Buffer
	if err := json.Compact(&compact, []byte(text)); err != nil {
		t.Fatal(err)
	}
	var shape struct {
		Registration registration.Registration `json:"registration"`
	}
	if err := json.Unmarshal(compact.Bytes(), &shape); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(state, "applications-v3", "registrations")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("ab", 24)
	if err := os.WriteFile(filepath.Join(dir, token+".json"), compact.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	index, err := json.Marshal(registrationProgramIndex{Version: 1, Entries: map[string]applicationV3Registration{}, Removals: []registrationProgramFile{},
		Revision: strings.Repeat("cd", 24), Programs: []registrationProgramFile{{Revision: token, Hash: applicationV3Hash(compact.Bytes()), Bytes: int64(compact.Len())}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), index, 0o600); err != nil {
		t.Fatal(err)
	}
	return shape.Registration
}

// TestDiffusersPackageStartsANinetyZeroRecordOnTheCPU starts the real
// runtime on 0.9.0's record of tools\pytorchd.exe, with that program gone
// and the Diffusers Image package root in its place: the package's own
// pytorchd, built from adopters/pytorch/provider. The start takes both
// names over and lists pytorch-image at the package's
// program, enabled, with the record's sets on its line. The engine and
// model files are absent, which stands in for a computer whose picture
// files are not held: the package's program starts with the person's words
// and answers that its engine is not installed, never a refusal of the
// program.
func TestDiffusersPackageStartsANinetyZeroRecordOnTheCPU(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	root := filepath.Join(tools, enginePackagesDir, "pytorch")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	provider := privateInput(t, "..", "adopters", "pytorch", "provider")
	program := filepath.Join(root, "pytorchd.exe")
	if out, err := exec.CommandContext(t.Context(), "go", "-C", provider, "build", "-buildvcs=false", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for _, name := range []string{packageDeclarationFile, enginePackageManifest, "models.json"} {
		b, err := os.ReadFile(filepath.Join(pytorchPackageSource(t), name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program = identity.CanonicalProgramPath(program)
	savedMachine, savedUser, savedImage, savedCheck := standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage, integrationMachineCheck = savedMachine, savedUser, savedImage, savedCheck
	})
	// The administrator-only check stands for a machine installation that
	// holds the unsigned test build.
	integrationMachineCheck = func(image string) error {
		if identity.SamePathName(image, program) {
			return nil
		}
		return errors.New("not the package")
	}
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, program) }
	imageIsOurs(t, true)

	self := testProgram(t)
	options, _ := isolatedRuntime(t)
	// A first start adopts the account into the state folder, as 0.9.0's
	// first start did; the record is then 0.9.0's, and the next start is
	// the update's.
	startInferenceRuntime(t, options)()
	seedNinetyZeroPyTorch(t, options.stateDir, tools, identity.CanonicalProgramPath(self), t.TempDir())
	startInferenceRuntime(t, options)
	dumpPackageLogs(t, options.endpoint, program, "pytorch-image")
	awaitProviderState(t, options.endpoint, "pytorch-image", "the package's picture provider", func(state fwire.DeclarationState, listed bool) (bool, string) {
		if listed && state.Readiness == fwire.DeclarationReadinessDisabled {
			return false, "the picture provider is disabled: " + state.Why
		}
		return listed && oasetup.SamePrograms(state.Declaration.Program, program) &&
			slices.Contains(state.Declaration.Arguments, "flux2-klein-4b") && slices.Contains(state.Declaration.Arguments, "flux2-klein-4b-compact") &&
			(state.Readiness == fwire.DeclarationReadinessReady || state.Readiness == fwire.DeclarationReadinessIdle), ""
	})

	app := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, options.endpoint, app, "pytorch-image", true)
	gwGrant(t, options, app, contentWriteAction, "output:image")
	gwGrant(t, options, app, contentReadAction, "output:image")
	image, err := client.New(options.endpoint).ResolveInferenceImage(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	type generated struct {
		reply iwire.ImageReply
		err   error
	}
	got := startPastActivation(t, func() generated {
		_, reply, err := image1Generate(t.Context(), image, iwire.ImageRequest{Model: "flux2-klein-4b", Mode: iwire.ImageModeGenerate, Prompt: "one red pixel",
			Size: "auto", Count: 1, Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
		return generated{reply, err}
	}, func(g generated) bool { return g.err == nil && g.reply.Reason == "activating:pytorch-image" })
	t.Logf("the picture request answered %v %s %s", got.err, got.reply.Outcome, got.reply.Reason)
	if got.err == nil && got.reply.Outcome == iwire.ReplyOutcomeCompleted {
		t.Fatal("a picture completed with no engine files")
	}
	if got.err != nil || got.reply.Reason != "engine:not_installed:pytorch-image" {
		t.Fatalf("a picture with no files held answered %v %s %s, want the program's engine:not_installed:pytorch-image", got.err, got.reply.Outcome, got.reply.Reason)
	}
}
