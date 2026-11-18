//go:build windows

package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	inferencejob "github.com/openabstractions/abstraction-inference/go/abstraction/inference/job"
	"github.com/openabstractions/abstraction-inference/go/abstraction/inference/speeds"
	japi "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
	rights "github.com/openabstractions/abstraction-rights/go/client"
)

// sdPackage is an installed OpenAbstractions for stable-diffusion.cpp
// package root: a test build of sdcpp-provider, a stand-in picture engine's
// build ZIP and the oa-engine.json that pins it, and a declaration.json that
// is the package's own declaration with the person's picture words after
// modelhost-media's line, as the takeover leaves a .23 picture server line.
type sdPackage struct {
	root, program, model string
}

const sdPictureModel = "user.Z-Image-Turbo"

// stageSdPackage writes the package root into tools' engine packages and the
// picture set's three part files.
// sdStandinDevice is the device the stand-in manifest declares.
var sdStandinDevice = "gpu"

func stageSdPackage(t *testing.T, tools string, videoSet string) sdPackage {
	t.Helper()
	gpp, err := exec.LookPath("g++")
	if err != nil {
		t.Skip("SKIPPED, NOT PASSED: the stand-in picture engine needs g++")
	}
	// A published abstractions checkout holds a part of openabstractions-flat;
	// each folder the stand-in compiles from is named on its own.
	includes := []string{
		privateInput(t, "..", "openabstractions-flat", "abstraction-identity", "cpp", "include"),
		privateInput(t, "..", "openabstractions-flat", "abstraction-identity", "cpp"),
		privateInput(t, "..", "openabstractions-flat", "abstraction-inference", "cpp"),
		privateInput(t, "..", "openabstractions-flat", "abstraction-job", "cpp"),
		privateInput(t, "..", "openabstractions-flat", "abstraction-rights", "cpp"),
		privateInput(t, "..", "openabstractions-flat", "abstraction-storage", "cpp"),
	}
	provider := privateInput(t, "..", "adopters", "sdcpp")
	scratch := t.TempDir()
	// The provider installs its engine read-only to the account; the
	// folder is unlocked before the temporary folder goes.
	t.Cleanup(func() {
		if err := programfiles.Unlock(filepath.Join(scratch, "modelhost-state")); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Logf("unlock the provider's state: %v", err)
		}
	})
	engineExe := filepath.Join(scratch, "sd-standin-engine.exe")
	args := []string{"-std=c++17", "-O1", "-static", "-pthread", "-o", engineExe, filepath.Join(provider, "testdata", "standin", "engine.cpp")}
	for _, dir := range includes {
		args = append(args, "-I", dir)
	}
	if out, err := exec.CommandContext(t.Context(), gpp, append(args, "-lws2_32", "-ladvapi32", "-lole32", "-lshell32")...).CombinedOutput(); err != nil {
		t.Fatalf("g++: %v\n%s", err, out)
	}
	program, err := os.ReadFile(engineExe)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tools, enginePackagesDir, "sdcpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	engineDir := root
	archive := filepath.Join(engineDir, "sd-standin.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zipped := zip.NewWriter(out)
	entry, err := zipped.Create("sd-standin-engine.exe")
	if err == nil {
		_, err = entry.Write(program)
	}
	if err = errors.Join(err, zipped.Close(), out.Close()); err != nil {
		t.Fatal(err)
	}
	zipBytes, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	manifest := fmt.Sprintf(`{"name":"stable-diffusion.cpp-standin","version":"0.1.0","publisher":"OpenAbstractions",
"title":"OpenAbstractions for stable-diffusion.cpp","serves":["abstraction.inference/image@1","abstraction.inference/video@1"],"binding":{"kind":"oa-ipc","kit":"sdcpp"},
"builds":[{"os":"windows","arch":"x64","backend":"cpu","program":"sd-standin-engine.exe",
"files":[{"path":"sd-standin-engine.exe","size":%d,"sha256":%q}],"archive":{"name":"sd-standin.zip","size":%d,"sha256":%q}}],
"arguments":[{"words":["--oa-endpoint","{endpoint}"]},{"words":["--diffusion-model","{part:diffusion_model}"]},
{"words":["--text-encoder","{part:text_encoder}"]},{"words":["--vae","{part:vae}"]}],
"parts":[{"role":"diffusion_model","formats":["safetensors"],"required":true,"loans":["path"]},
{"role":"text_encoder","formats":["safetensors"],"required":true,"loans":["path"]},
{"role":"vae","formats":["safetensors"],"required":true,"loans":["path"]},
{"role":"audio_vae","formats":["safetensors"],"required":false,"loans":["path"]},
{"role":"upscaler","formats":["safetensors"],"required":false,"loans":["path"]}],
"resources":{"device":%q,"base":1048576}}`, len(program), sum(program), len(zipBytes), sum(zipBytes), sdStandinDevice)
	if err := os.WriteFile(filepath.Join(engineDir, "oa-engine.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	providerProgram := filepath.Join(root, "sdcpp-provider.exe")
	build := exec.CommandContext(t.Context(), "go", "-C", provider, "build", "-buildvcs=false", "-tags", "oa_identitytest", "-o", providerProgram, "./cmd/sdcpp-provider")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build sdcpp-provider: %v\n%s", err, out)
	}
	providerProgram = identity.CanonicalProgramPath(filepath.Clean(providerProgram))
	for _, name := range []string{"models.json"} {
		raw, err := os.ReadFile(filepath.Join(provider, "manifest", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	set := filepath.Join(scratch, "sd", sdPictureModel)
	if err := os.MkdirAll(set, 0o700); err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, part := range []string{"diffusion_model", "text_encoder", "vae"} {
		file := filepath.Join(set, part+".safetensors")
		if err := os.WriteFile(file, make([]byte, 4096), 0o600); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, "--part", part+"="+file)
	}
	shipped, err := os.ReadFile(filepath.Join(provider, "manifest", packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(shipped)
	if err != nil {
		t.Fatal(err)
	}
	self := testProgram(t)
	pictures := &spec.Providers[0]
	pictures.Arguments = append(pictures.Arguments, append([]string{"--model", sdPictureModel, "--state", filepath.Join(scratch, "modelhost-state"),
		"--runtime-program", identity.CanonicalProgramPath(self)}, parts...)...)
	pictures.Models = []registration.ScopedModel{{Modality: "image", Model: sdPictureModel}}
	if videoSet != "" {
		// The words a 0.9.0 model host line carried for its video set, as
		// the update moves them to modelhost-video.
		video := &spec.Providers[1]
		video.Arguments = append(video.Arguments, "--resource", "card:0", "--runtime-program", identity.CanonicalProgramPath(self),
			"--state", filepath.Join(scratch, "modelhost-state"), "--video-kind", "sdcpp", "--video-model", videoSet)
		video.Models = []registration.ScopedModel{{Modality: "video", Model: videoSet}}
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), registration.EncodeRegistrationSpec(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		//unchecked: diagnostics of a failed run
		_ = filepath.WalkDir(filepath.Join(scratch, "modelhost-state"), func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			info, _ := d.Info()
			t.Logf("state file %s (%d bytes)", path, info.Size())
			if info.Size() < 4096 && !strings.HasSuffix(path, ".exe") {
				raw, _ := os.ReadFile(path)
				t.Logf("%s", raw)
			}
			return nil
		})
	})
	return sdPackage{root: root, program: providerProgram, model: sdPictureModel}
}

// TestSdPackageServesPicture starts the real runtime with an installed
// OpenAbstractions for stable-diffusion.cpp package and no modelhostd in its
// tools folder. The package's provider registers with no question, lists
// the picture set, installs its engine from the build ZIP in its own root
// and makes one picture end to end with the stand-in engine.
// TestAnInstalledCpuPackageHoldsMemory starts the sd package with a cpu
// stand-in on a runtime that serves no package by path. The package root's
// own provider holds memory, as the installed model host would, and makes
// one picture.
func TestAnInstalledCpuPackageHoldsMemory(t *testing.T) {
	sdStandinDevice = "cpu"
	t.Cleanup(func() { sdStandinDevice = "gpu" })
	TestSdPackageServesPicture(t)
}

func TestSdPackageServesPicture(t *testing.T) {
	// The provider's state folder proves its engine install only under a
	// protected DACL, as an account's provider state has.
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	pkg := stageSdPackage(t, tools, "")
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, pkg.program) }
	if _, err := os.Lstat(filepath.Join(tools, "modelhostd.exe")); err == nil {
		t.Fatal("the tools folder holds modelhostd.exe")
	}

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	dumpPackageLogs(t, options.endpoint, pkg.program, "modelhost-media")
	awaitProviderState(t, options.endpoint, "modelhost-media", "the package's picture server", func(state fwire.DeclarationState, listed bool) (bool, string) {
		if listed && state.Readiness == fwire.DeclarationReadinessDisabled {
			return false, "the picture server is disabled: " + state.Why
		}
		return listed && (state.Readiness == fwire.DeclarationReadinessReady || state.Readiness == fwire.DeclarationReadinessIdle), ""
	})

	routerLists(t, options.endpoint, pkg.model)

	self := testProgram(t)
	app := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, options.endpoint, app, "modelhost-media", true)
	gwGrant(t, options, app, contentWriteAction, "output:image")
	gwGrant(t, options, app, contentReadAction, "output:image")
	image, err := client.New(options.endpoint).ResolveInferenceImage(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	type generated struct {
		results []iwire.ImageResult
		reply   iwire.ImageReply
		err     error
	}
	// The first call starts the on-demand provider; an answer of
	// activating:modelhost-media asks the caller to call again.
	first := startPastActivation(t, func() generated {
		results, reply, err := image1Generate(t.Context(), image, iwire.ImageRequest{Model: pkg.model, Mode: iwire.ImageModeGenerate, Prompt: "one red pixel",
			Size: "auto", Count: 1, Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}})
		return generated{results, reply, err}
	}, func(g generated) bool { return g.err == nil && g.reply.Reason == "activating:modelhost-media" })
	results, reply, err := first.results, first.reply, first.err
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	if reply.Outcome != iwire.ReplyOutcomeCompleted || len(results) != 1 || reply.Images != 1 {
		t.Fatalf("the picture read %s %s, %d results", reply.Outcome, reply.Reason, len(results))
	}
	t.Logf("the package's provider made %s, %d bytes", results[0].Delivery.Digest, results[0].Delivery.Size)

	// The Panel resolves speeds@1 through the runtime's registry, and the
	// installed package's picture is a measured speed there.
	if speed := pictureSpeed(t, options.endpoint, pkg.model); speed.Requests < 1 {
		t.Fatalf("the picture's speed counts %d requests", speed.Requests)
	}

	// The provider's own records read by its declared name, as a developer
	// reads them with `openabstractions logs --app modelhost-media`.
	allowLogRead(t, options.endpoint, pkg.program)
	var own, why strings.Builder
	if err := logsCommand([]string{"--endpoint", options.endpoint, "--timeout", "20s", "--app", "modelhost-media"}, &own, &why); err != nil {
		t.Fatalf("logs --app modelhost-media: %v %s", err, why.String())
	}
	if !strings.Contains(own.String(), "sdcpp-provider") || !strings.Contains(own.String(), "stable-diffusion.cpp-standin") {
		t.Fatalf("logs --app modelhost-media shows none of the provider's records:\n%s%s", own.String(), why.String())
	}

	// One name blocked leaves the other working: a block on
	// modelhost-video leaves pictures answering, and a block on
	// modelhost-media refuses them.
	request := iwire.ImageRequest{Model: pkg.model, Mode: iwire.ImageModeGenerate, Prompt: "one red pixel", Size: "auto", Count: 1,
		Guarantees: []iwire.RequestGuarantee{iwire.RequestGuaranteeLocalOnly}}
	setCompleteRule(t, options.endpoint, app, "modelhost-video", false)
	if _, reply, err := image1Generate(t.Context(), image, request); err != nil || reply.Outcome != iwire.ReplyOutcomeCompleted {
		t.Fatalf("a block on modelhost-video stopped pictures: %v %s %s", err, reply.Outcome, reply.Reason)
	}
	setCompleteRule(t, options.endpoint, app, "modelhost-media", false)
	if _, reply, err := image1Generate(t.Context(), image, request); err == nil && reply.Outcome == iwire.ReplyOutcomeCompleted {
		t.Fatal("a block on modelhost-media left pictures answering")
	}
}

// TestSdPackageStartsTheMovedVideoLine starts the real runtime with the
// package's modelhost-video carrying the words of a 0.9.0 video set. The
// provider accepts every word, lists the set under its old name, and answers
// a video job with the cause when no sd-server is installed in its state
// folder. The job itself is covered by the model host's own video tests.
func TestSdPackageStartsTheMovedVideoLine(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	const set = "fastwan2.2-ti2v-5b"
	pkg := stageSdPackage(t, tools, set)
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, pkg.program) }

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	dumpPackageLogs(t, options.endpoint, pkg.program, "modelhost-video")
	awaitProviderState(t, options.endpoint, "modelhost-video", "the package's video server", func(state fwire.DeclarationState, listed bool) (bool, string) {
		if listed && state.Readiness == fwire.DeclarationReadinessDisabled {
			return false, "the video server is disabled: " + state.Why
		}
		return listed && (state.Readiness == fwire.DeclarationReadinessReady || state.Readiness == fwire.DeclarationReadinessIdle), ""
	})
	routerLists(t, options.endpoint, set)
	self := testProgram(t)
	app := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, options.endpoint, app, "modelhost-video", true)
	gwGrant(t, options, app, contentWriteAction, "output:video")
	gwGrant(t, options, app, contentReadAction, "output:video")
	// The job service decides submit on job:inference again when it claims
	// the work; the person's answer to the first job writes this rule.
	gwGrant(t, options, app, host.JobSubmitAction, host.JobKindResource(inference.InferenceJobKind))
	// A video is an inference job of profile video, as apps submit it.
	w := newWaiting(0)
	machine := client.New(options.endpoint)
	required := []string{inference.RecoverableUpstreamGuarantee}
	jobs, err := resolveAcceptanceRequiring(w, "test", endpointExplicit, machine, required)
	if err != nil {
		t.Fatal(err)
	}
	request := inferencejob.Request{Profile: inferencejob.ProfileVideo, DurationMs: 1000, Image: inferencejob.ImageRequest{Model: set,
		Mode: inferencejob.ModeGenerate, Prompt: "a red pixel", Size: "auto", Count: 1,
		Guarantees: []inferencejob.RequestGuarantee{inferencejob.RequestGuaranteeLocalOnly}}}
	call, done := w.call()
	window, err := japi.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(call).GetHistoryWindow()
	done()
	if err != nil {
		t.Fatal(err)
	}
	submission := japi.Submission{Kind: inference.InferenceJobKind, Spec: inferencejob.Encode(&inferencejob.Document{Request: &request}),
		RequiredGuarantees: required, Label: "moved video line",
		Identity: japi.RequestIdentity{HistoryEpoch: window.HistoryEpoch, Key: "sd-package-video"}}
	if _, err := submit(w, "test", jobs, submission); err != nil {
		t.Fatalf("video job: %v", err)
	}
	snapshot, err := follow(w, "test", operationsFollower{jobs}, submission.Identity, nil)
	if err != nil {
		t.Fatalf("video job: %v", err)
	}
	if snapshot.State == japi.WorkStateComplete {
		t.Fatal("a video job completed with no sd-server installed")
	}
	cause := fmt.Sprintf("%+v", snapshot.Failure)
	if !strings.Contains(cause, "stable-diffusion.cpp") && !strings.Contains(cause, "sd-server") && !strings.Contains(cause, "engine") {
		t.Fatalf("the video job names no engine cause: %s", cause)
	}
	t.Logf("the video job ended %s: %s", snapshot.State, cause)
}

// TestSdPackageStartFailureIsReadable starts the package's modelhost-video
// with a word its provider refuses at start. The provider's own sentence is
// read with `openabstractions logs --app modelhost-video`, as a developer
// whose package does not start reads it.
func TestSdPackageStartFailureIsReadable(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	const set = "fastwan2.2-ti2v-5b"
	pkg := stageSdPackage(t, tools, set)
	declared := filepath.Join(pkg.root, packageDeclarationFile)
	raw, err := os.ReadFile(declared)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(raw)
	if err != nil {
		t.Fatal(err)
	}
	// The flag parser takes the last --video-kind; the provider refuses it.
	spec.Providers[1].Arguments = append(spec.Providers[1].Arguments, "--video-kind", "not-an-engine")
	if err := os.WriteFile(declared, registration.EncodeRegistrationSpec(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, pkg.program) }

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	awaitProviderState(t, options.endpoint, "modelhost-video", "the package's video server", func(state fwire.DeclarationState, listed bool) (bool, string) {
		return listed, ""
	})
	self := testProgram(t)
	app := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, options.endpoint, app, "modelhost-video", true)
	gwGrant(t, options, app, contentWriteAction, "output:video")
	gwGrant(t, options, app, contentReadAction, "output:video")
	gwGrant(t, options, app, host.JobSubmitAction, host.JobKindResource(inference.InferenceJobKind))
	w := newWaiting(0)
	required := []string{inference.RecoverableUpstreamGuarantee}
	jobs, err := resolveAcceptanceRequiring(w, "test", endpointExplicit, client.New(options.endpoint), required)
	if err != nil {
		t.Fatal(err)
	}
	request := inferencejob.Request{Profile: inferencejob.ProfileVideo, DurationMs: 1000, Image: inferencejob.ImageRequest{Model: set,
		Mode: inferencejob.ModeGenerate, Prompt: "a red pixel", Size: "auto", Count: 1,
		Guarantees: []inferencejob.RequestGuarantee{inferencejob.RequestGuaranteeLocalOnly}}}
	call, done := w.call()
	window, err := japi.NewRecoverableAcceptanceClient(jobs.Transport()).WithContext(call).GetHistoryWindow()
	done()
	if err != nil {
		t.Fatal(err)
	}
	submission := japi.Submission{Kind: inference.InferenceJobKind, Spec: inferencejob.Encode(&inferencejob.Document{Request: &request}),
		RequiredGuarantees: required, Label: "a provider that does not start",
		Identity: japi.RequestIdentity{HistoryEpoch: window.HistoryEpoch, Key: "sd-package-start-failure"}}
	if _, err := submit(w, "test", jobs, submission); err != nil {
		t.Fatalf("video job: %v", err)
	}
	if _, err := follow(w, "test", operationsFollower{jobs}, submission.Identity, nil); err != nil {
		t.Logf("video job: %v", err)
	}
	allowLogRead(t, options.endpoint, pkg.program)
	var own, why strings.Builder
	if err := logsCommand([]string{"--endpoint", options.endpoint, "--timeout", "20s", "--app", "modelhost-video"}, &own, &why); err != nil {
		t.Fatalf("logs --app modelhost-video: %v %s", err, why.String())
	}
	if !strings.Contains(own.String(), "not-an-engine") {
		t.Fatalf("logs --app modelhost-video does not show why the provider did not start:\n%s%s", own.String(), why.String())
	}
}

// routerLists checks the runtime's model listing, the one apps read, names
// model. `models hosts` lists only the chat models the model host hosts.
func routerLists(t *testing.T, endpoint, model string) {
	t.Helper()
	routes, err := client.New(endpoint).ResolveRouter(t.Context(), client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := routes.WithContext(t.Context()).Models(true)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(listed), `"`+model+`"`) {
		t.Fatalf("the model listing does not name %s: %s", model, listed)
	}
}

// allowLogRead gives this test's program the person's application-log rule
// on program, as the person's answer to the first read would.
func allowLogRead(t *testing.T, endpoint, program string) {
	t.Helper()
	self := testProgram(t)
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run after t.Context ends; the rule is written in one.
	ctx := context.WithoutCancel(t.Context())
	operator, err := client.New(endpoint).ResolveRightsOperatorV2(ctx, client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatal(err)
	}
	subject := rights.Subject{Account: account.Uid, Program: identity.CanonicalProgramPath(filepath.Clean(self))}
	if err := writeEngineCheckLogRead(ctx, operator, subject, logReadSelection(program)); err != nil {
		t.Fatalf("the rule to read %s's records: %v", program, err)
	}
}

// dumpPackageLogs logs, when the test failed, the provider's own records as
// `openabstractions logs --app <provider name>` reads them, and the
// runtime's records about engines and refusals.
func dumpPackageLogs(t *testing.T, endpoint, program, name string) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		allowLogRead(t, endpoint, program)
		if registry, err := client.New(endpoint).ResolveRegistry(context.WithoutCancel(t.Context()), client.Requirements{}); err == nil {
			if list, err := registry.WithContext(context.WithoutCancel(t.Context())).Declarations(); err == nil {
				for _, state := range list.Declarations {
					if state.Declaration.Name == name {
						t.Logf("%s starts %s %q; %s: %s", name, state.Declaration.Program, state.Declaration.Arguments, state.Readiness, state.Why)
					}
				}
			}
		}
		var own, why strings.Builder
		err := logsCommand([]string{"--endpoint", endpoint, "--timeout", "20s", "--app", name}, &own, &why)
		t.Logf("logs --app %s: %v %s\n%s", name, err, why.String(), own.String())
		var logs, diagnostics strings.Builder
		logsErr := logsCommand([]string{"--endpoint", endpoint, "--timeout", "20s"}, &logs, &diagnostics)
		for _, line := range strings.Split(logs.String(), "\n") {
			lower := strings.ToLower(line)
			if strings.Contains(lower, "modelhost") || strings.Contains(lower, "engine") || strings.Contains(lower, "rights") || strings.Contains(line, "WARN") || strings.Contains(line, "ERROR") {
				t.Log(line)
			}
		}
		t.Logf("logs: %v %s", logsErr, diagnostics.String())
	})
}

// pictureSpeed waits, through speeds@1 resolved from the registry at
// endpoint, for the measured image speed of model.
func pictureSpeed(t *testing.T, endpoint, model string) speeds.Speed {
	t.Helper()
	binding, err := fixtureMachine(t, endpoint).ResolveService(t.Context(), "abstraction.inference/speeds@1", client.Requirements{Scope: client.ScopeLocal})
	if err != nil {
		t.Fatalf("resolve speeds@1: %v", err)
	}
	reader := speeds.NewSpeedsClient(binding.Transport().WithContext(t.Context()))
	for t.Context().Err() == nil {
		page, err := reader.List("", 64)
		if err != nil || page.Outcome != speeds.SpeedListOutcomeListed {
			t.Fatalf("speeds@1 List: %+v %v", page, err)
		}
		for _, s := range page.Speeds {
			if s.Modality == "image" && s.Model == model {
				return s
			}
		}
		if _, err := reader.Observe(page.Version, 30000); err != nil {
			t.Fatalf("speeds@1 Observe: %v", err)
		}
	}
	t.Fatalf("speeds@1 lists no image speed of %s", model)
	return speeds.Speed{}
}
