//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// TestEngineCheckRunsAPackageRoot checks the stable-diffusion.cpp package
// root, with a stand-in picture engine, the way a developer checks their own
// package: `openabstractions engine check <root>` starts the root's own
// provider on a runtime of its own with the models its models.json offers,
// and makes one picture and one video through it. Nothing reaches the
// person's runtime.
func TestEngineCheckRunsAPackageRoot(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	pkg := stageSdPackage(t, t.TempDir(), "")
	declared := filepath.Join(pkg.root, packageDeclarationFile)
	staged, err := os.ReadFile(declared)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(staged)
	if err != nil {
		t.Fatal(err)
	}
	// The person's picture words the stage wrote, without the runtime and
	// state words the check gives itself.
	var words []string
	extra := spec.Providers[0].Arguments[4:]
	for i := 0; i < len(extra); i++ {
		if extra[i] == "--state" || extra[i] == "--runtime-program" {
			i++
			continue
		}
		words = append(words, extra[i])
	}
	shipped, err := os.ReadFile(filepath.Join(privateInput(t, "..", "adopters", "sdcpp", "manifest"), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(declared, shipped, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSums(t, pkg.root)

	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	tools := buildOpenAbstractions(t)
	temp := shortTemp(t)
	check := func(provider string, words []string) map[string]engineCase {
		args := append([]string{"engine", "check", pkg.root, "--json", "--provider", provider, "--"}, words...)
		cmd := exec.CommandContext(t.Context(), tools, args...)
		cmd.Env = append(os.Environ(), "TMP="+temp, "TEMP="+temp, "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
		var out, diagnostics strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &diagnostics
		runErr := cmd.Run()
		var report engineCheckOutput
		if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
			t.Fatalf("engine check --json: %v (%v)\n%s\n%s", err, runErr, out.String(), diagnostics.String())
		}
		var lines strings.Builder
		if err := printEngineCheck(&lines, report); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s%s", lines.String(), diagnostics.String())
		results := map[string]engineCase{}
		for _, c := range report.Cases {
			results[c.Case] = c
		}
		return results
	}
	results := check("modelhost-media", words)
	for _, name := range []string{caseRootFiles, caseRootDeclaration, caseRootManifest, rootStartCase("modelhost-media"),
		rootCallCase("modelhost-media", imageContract)} {
		if results[name].Result != enginePass {
			t.Errorf("%s: %s %s", name, results[name].Result, results[name].Reason)
		}
	}
	// The video provider is declared with the video model models.json
	// offers. Without words that name its files the check makes no call,
	// and the case says which model it holds no file of.
	results = check("modelhost-video", nil)
	if start := results[rootStartCase("modelhost-video")]; start.Result != enginePass {
		t.Errorf("the video provider's start: %s %s", start.Result, start.Reason)
	}
	if video := results[rootCallCase("modelhost-video", inference.VideoContract)]; video.Result != engineIncomplete ||
		!strings.Contains(video.Reason, "not called") || !strings.Contains(video.Reason, "ltx-2.5") {
		t.Errorf("the video provider's case: %s %s", video.Result, video.Reason)
	}
	// With the person's words the check's job reaches the video provider,
	// and the case reads the provider's own answer.
	results = check("modelhost-video", words)
	if video := results[rootCallCase("modelhost-video", inference.VideoContract)]; video.Result == engineIncomplete ||
		!strings.Contains(video.Reason, "ltx-2.5") || strings.Contains(video.Reason, "declares no model") {
		t.Errorf("the video provider's case with words: %s %s", video.Result, video.Reason)
	}
	if state := declarationState(t, person.endpoint, "modelhost-media"); state != nil {
		t.Errorf("the person's runtime lists modelhost-media: %+v", state)
	}
}

// TestEngineCheckLeavesTheAccountsEngineFolder checks the llama.cpp package
// root, whose provider stages its engine from the ZIP in its root. The check
// answers one chat turn, and the account's engine folder stays as it was:
// the provider staged into the check's scratch folder.
func TestEngineCheckLeavesTheAccountsEngineFolder(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	pkg := stageLlamaPackage(t, t.TempDir(), packageWords)
	staged, err := os.ReadFile(filepath.Join(pkg.root, packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(staged)
	if err != nil {
		t.Fatal(err)
	}
	args := spec.Providers[0].Arguments
	var config string
	for i := range args[:len(args)-1] {
		if args[i] == "--config" {
			config = args[i+1]
		}
	}
	shipped, err := os.ReadFile(filepath.Join(privateInput(t, "..", "adopters", "llamacpp", "manifest"), packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg.root, packageDeclarationFile), shipped, 0o600); err != nil {
		t.Fatal(err)
	}
	// The pack step pins the root's files in oa-engine.json again.
	pinRootFiles(t, pkg.root)
	writeSums(t, pkg.root)

	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	tools := buildOpenAbstractions(t)
	temp, account := shortTemp(t), t.TempDir()
	cmd := exec.CommandContext(t.Context(), tools, "engine", "check", pkg.root, "--json", "--model", pkg.model,
		"--", "--model", spec.Providers[0].Models[0].Model+"="+modelOf(args), "--config", config)
	cmd.Env = append(os.Environ(), "TMP="+temp, "TEMP="+temp, "LOCALAPPDATA="+account, "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
	var out, diagnostics strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	runErr := cmd.Run()
	var report engineCheckOutput
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("engine check --json: %v (%v)\n%s\n%s", err, runErr, out.String(), diagnostics.String())
	}
	var lines strings.Builder
	if err := printEngineCheck(&lines, report); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s%s", lines.String(), diagnostics.String())
	for _, c := range report.Cases {
		want := enginePass
		if c.Case == rootCallCase("modelhost", "abstraction.inference/embed@1") {
			// The chat model is no embedding model.
			want = engineIncomplete
		}
		if c.Result != want {
			t.Errorf("%s: %s %s, want %s", c.Case, c.Result, c.Reason, want)
		}
	}
	engines := filepath.Join(account, "OpenAbstractions", "engines")
	if left, err := os.ReadDir(engines); err == nil {
		t.Errorf("the check staged into the account's engine folder %s: %v", engines, left)
	}
}

// modelOf is the store reference of the --model word in args.
func modelOf(args []string) string {
	for i := range args[:len(args)-1] {
		if args[i] == "--model" {
			_, ref, _ := strings.Cut(args[i+1], "=")
			return ref
		}
	}
	return ""
}

// writeSums writes root's SHA256SUMS as the pack scripts write it.
func writeSums(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if e.Type().IsRegular() && e.Name() != packageRootSums {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		sum, err := rootFileSHA256(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "%s  %s\n", sum, name)
	}
	if err := os.WriteFile(filepath.Join(root, packageRootSums), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

// buildOpenAbstractions builds this checkout's openabstractions into an
// administrator-placed folder and answers its path.
func buildOpenAbstractions(t *testing.T) string {
	t.Helper()
	return buildOpenAbstractionsWith(t, false)
}

// buildOpenAbstractionsWith builds the openabstractions command, and with
// inventory the inventoryd of this checkout beside it, as the installation
// places them.
func buildOpenAbstractionsWith(t *testing.T, inventory bool) string {
	t.Helper()
	dir := t.TempDir()
	exe := programFileName("openabstractions.exe")
	module, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(t.Context(), "go", "-C", module, "build", "-buildvcs=false", "-tags", "oa_identitytest", "-o", filepath.Join(dir, exe), ".")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build openabstractions: %v\n%s", err, out)
	}
	if inventory {
		stores, err := filepath.Abs(privateInput(t, "..", "openabstractions-flat", "abstraction-storage-over-local-stores", "go"))
		if err != nil {
			t.Fatal(err)
		}
		build := exec.CommandContext(t.Context(), "go", "-C", stores, "build", "-buildvcs=false", "-o", filepath.Join(dir, "inventoryd.exe"), "./cmd/inventoryd")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build inventoryd: %v\n%s", err, out)
		}
	}
	return filepath.Join(trustedpathtest.PlaceTree(t, dir), exe)
}

// shortTemp is a scratch TEMP for the check with a short path. A provider's
// engine folder lies deep inside the check's scratch folder, and Windows
// starts no program whose working folder is longer than MAX_PATH; a
// person's TEMP is short, a test's folder is not.
func shortTemp(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ec")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		//unchecked: a folder the check left is reported by the test that reads it
		_ = os.RemoveAll(dir)
	})
	return dir
}

// TestEngineCheckRunsTheTemplatesPackageRoot builds the engine template's
// stand-in engine, packs a copy of the template into a package root with
// `pack.py root`, and checks that root: its provider, built with the
// pinned manifest, serves chat@3 and speech@1 from the root's engine build,
// and a chat@1 app reaches it too.
// The provider takes no word but its declared ones and the runtime's
// --runtime-program and --state.
func TestEngineCheckRunsTheTemplatesPackageRoot(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	root := filepath.Join(t.TempDir(), "engines", "engine-template")
	packTemplateRoot(t, vcvars, root)

	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	tools := buildOpenAbstractions(t)
	cmd := exec.CommandContext(t.Context(), tools, "engine", "check", root, "--json")
	cmd.Env = append(os.Environ(), "TMP="+shortTemp(t), "TEMP="+shortTemp(t), "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
	var out, diagnostics strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	runErr := cmd.Run()
	var report engineCheckOutput
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("engine check --json: %v (%v)\n%s\n%s", err, runErr, out.String(), diagnostics.String())
	}
	var lines strings.Builder
	if err := printEngineCheck(&lines, report); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s%s", lines.String(), diagnostics.String())
	if strings.Contains(lines.String(), "(): ") {
		t.Error("a line carries an empty ()")
	}
	called := map[string]bool{}
	for _, c := range report.Cases {
		called[c.Case] = true
		if c.Result != enginePass {
			t.Errorf("%s: %s %s", c.Case, c.Result, c.Reason)
		}
	}
	// An app that speaks only chat@1 is checked beside the chat@3 caller.
	// The chat@3 answer is checked for pieces and for a cancel in the middle.
	for _, want := range []string{rootCallCase("engine-template", inference.ChatV3Contract), rootCallCase("engine-template", inference.Contract),
		rootPiecesCase("engine-template"), rootCancelCase("engine-template")} {
		if !called[want] {
			t.Errorf("engine check printed no line for %s", want)
		}
	}
	if runErr != nil {
		t.Errorf("engine check: %v", runErr)
	}
}

// packTemplateRoot builds the engine template's stand-in engine with MSVC
// and packs a copy of the template into root with `pack.py root`.
func packTemplateRoot(t *testing.T, vcvars, root string) {
	t.Helper()
	packTemplateRootWords(t, vcvars, root, "")
}

// packTemplateRootWords is packTemplateRoot with words, when given, as the
// first line of the build's model file.
func packTemplateRootWords(t *testing.T, vcvars, root, words string) {
	t.Helper()
	packTemplateRootRelease(t, vcvars, root, words, "")
}

// packTemplateRootRelease is packTemplateRootWords with release, when given,
// as the package's release.
func packTemplateRootRelease(t *testing.T, vcvars, root, words, release string) {
	t.Helper()
	packTemplateFrom(t, vcvars, "", root, words, release, nil)
}

// packTemplateFrom is packTemplateRootRelease from the engine template and
// libraries of the checkout repo, this one when empty, with models, when
// given, as the package's models.json.
func packTemplateFrom(t *testing.T, vcvars, repo, root, words, release string, models []byte) {
	t.Helper()
	source := filepath.Join(repo, "adopters", "engine-template")
	if repo == "" {
		repo = ".."
		source = privateInput(t, "..", "adopters", "engine-template")
	}
	template, err := filepath.Abs(source)
	if err != nil {
		t.Fatal(err)
	}
	// A copy, so the pins pack.py writes beside the provider's source stay
	// out of this checkout.
	copied := filepath.Join(t.TempDir(), "engine-template")
	if err := os.CopyFS(copied, os.DirFS(template)); err != nil {
		t.Fatal(err)
	}
	if release != "" {
		manifest := filepath.Join(copied, "manifest", "oa-engine.json")
		raw, err := os.ReadFile(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifest, bytes.Replace(raw, []byte(`"version": "0.1.0"`), []byte(`"version": "`+release+`"`), 1), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if models != nil {
		if err := os.WriteFile(filepath.Join(copied, "manifest", "models.json"), models, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	built := filepath.Join(t.TempDir(), "built")
	flat, err := filepath.Abs(filepath.Join(repo, "openabstractions-flat"))
	if err != nil {
		t.Fatal(err)
	}
	bat := filepath.Join(t.TempDir(), "build.bat")
	script := fmt.Sprintf("@echo off\r\ncall \"%s\" \"%s\" \"%s\" \"%s\" || exit /b 1\r\n", filepath.Join(copied, "engine", "build.bat"), vcvars, built, flat)
	if err := os.WriteFile(bat, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(t.Context(), "cmd", "/c", bat).CombinedOutput(); err != nil {
		t.Fatalf("build.bat: %v\n%s", err, out)
	}
	if words != "" {
		if err := os.WriteFile(filepath.Join(built, "engine-template-words.txt"), []byte(words+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pack := exec.CommandContext(t.Context(), "py", "-3.12", "-I", filepath.Join(copied, "pack.py"), "root", built, root)
	pack.Env = append(os.Environ(), "GOWORK="+workspaceIn(t, repo, filepath.Join(copied, "provider")), "GOFLAGS=-tags=oa_identitytest")
	if out, err := pack.CombinedOutput(); err != nil {
		t.Fatalf("pack.py root: %v\n%s", err, out)
	}

}

// TestAnInstalledTemplatePackageAnswersApps installs the engine template's
// package root in the tools folder's engines folder, as its installer
// places it, on a runtime that serves no package by path. Its provider,
// whose serve-package line serves its own root, answers a chat@3 and a
// speech@1 caller, and a caller that speaks only chat@1 gets the
// engine's answer over the provider's chat@3.
func TestAnInstalledTemplatePackageAnswersApps(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	root := filepath.Join(tools, enginePackagesDir, "engine-template")
	packTemplateRoot(t, vcvars, root)
	program := filepath.Join(root, "engine-template-provider.exe")
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	imageIsOurs(t, true)
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, program) }

	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	dumpPackageLogs(t, options.endpoint, program, "engine-template")
	self := testProgram(t)
	app := identity.NormalizeSubjectProgram(self)
	setCompleteRule(t, options.endpoint, app, "engine-template", true)
	gwGrant(t, options, app, contentWriteAction, "output:speech")
	gwGrant(t, options, app, contentReadAction, "output:speech")

	deadline, ok := t.Deadline()
	if !ok {
		deadline = time.Now().Add(engineCheckBudget)
	}
	probe := &engineCheck{w: newWaiting(time.Until(deadline)), machine: client.New(options.endpoint), provider: "engine-template",
		manifest: &engine.EngineManifest{Name: "engine-template"}, cases: map[string]*engineCase{}}
	defer probe.w.stop()
	for _, contract := range []string{inference.ChatV3Contract, inference.SpeechContract} {
		probe.add(contract)
		for {
			probe.callContract(contract)
			if k := probe.cases[contract]; !strings.Contains(k.Reason, "activating:") || t.Context().Err() != nil {
				break
			}
		}
		if k := probe.cases[contract]; k.Result != enginePass {
			t.Errorf("%s: %s %s", contract, k.Result, k.Reason)
		}
	}

	chat, err := client.New(options.endpoint).ResolveInferenceChat(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	type turn struct {
		reply inferenceclient.Reply
		err   error
	}
	got := startPastActivation(t, func() turn {
		reply, err := chat1Complete(t.Context(), chat, inferenceclient.Request{Model: "engine-template", Options: &inferenceclient.Options{MaxOutput: 16},
			Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: "Say hi."}}}}})
		return turn{reply, err}
	}, func(r turn) bool {
		return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
	})
	if got.err != nil {
		t.Fatalf("complete: %v", got.err)
	}
	reply := got.reply
	t.Logf("a chat@1 caller got %s %q, text %q", reply.Outcome, reply.Reason, replyText(reply))
	switch {
	case reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) != "Hello from the engine template.":
		t.Errorf("the chat@1 turn reads %s %q, text %q, want the engine's answer", reply.Outcome, reply.Reason, replyText(reply))
	case reply.Reason == enginePackageByPathReason:
		t.Errorf("the installed package is refused as a package by path")
	case reply.Outcome == inferenceclient.ReplyOutcomeCompleted && replyText(reply) == "":
		t.Errorf("the chat@1 turn completed empty")
	case reply.Outcome != inferenceclient.ReplyOutcomeCompleted && reply.Reason == "":
		t.Errorf("the chat@1 turn was refused %s with no reason", reply.Outcome)
	}

	// An agent's plain completion, through the MCP gateway's
	// oa_inference_complete tool, reaches the same engine.
	oa, err := gateway.NewOA(client.New(options.endpoint), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := gateway.NewServer(oa).Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "template-agent", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	called, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: gateway.ToolComplete,
		Arguments: map[string]any{"model": "engine-template", "prompt": "Say hi.", "hosting": "local", "max_output": 16}})
	if err != nil {
		t.Fatalf("oa_inference_complete: %v", err)
	}
	var text strings.Builder
	for _, c := range called.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}
	if called.IsError || !strings.Contains(text.String(), "Hello from the engine template.") {
		t.Errorf("oa_inference_complete answered error=%v %q, want the engine's answer", called.IsError, text.String())
	}
}

// workspaceWith writes a go.work that is this checkout's, with provider in
// place of the engine template's provider, and answers its path.
func workspaceWith(t *testing.T, provider string) string {
	t.Helper()
	return workspaceIn(t, "..", provider)
}

// workspaceIn is workspaceWith over the checkout at dir, with the modules
// that checkout holds.
func workspaceIn(t *testing.T, dir, provider string) string {
	t.Helper()
	repo, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(repo, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		switch trimmed := strings.TrimSpace(line); {
		case trimmed == "./adopters/engine-template":
			line = "\t" + strconv.Quote(provider)
		case strings.HasPrefix(trimmed, "./"):
			// A checkout exported in part keeps the modules it holds.
			if _, err := os.Stat(filepath.Join(repo, trimmed)); err != nil {
				continue
			}
			line = "\t" + strconv.Quote(filepath.Join(repo, trimmed))
		case strings.Contains(line, "=> ./"):
			before, after, _ := strings.Cut(line, "=> ./")
			if _, err := os.Stat(filepath.Join(repo, strings.TrimSpace(after))); err != nil {
				continue
			}
			line = before + "=> " + strconv.Quote(filepath.Join(repo, strings.TrimSpace(after)))
		}
		b.WriteString(line + "\n")
	}
	work := filepath.Join(t.TempDir(), "go.work")
	if err := os.WriteFile(work, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return work
}

// TestEngineCheckShowsTheEnginesOwnLines checks the template's package root
// with a setting its engine refuses. The engine writes its reason on stderr
// and exits; the failed call's line names the provider's reason for the end
// and carries the engine's own line.
func TestEngineCheckShowsTheEnginesOwnLines(t *testing.T) {
	vcvars := os.Getenv("OA_ENDPOINT_VCVARS")
	if vcvars == "" {
		t.Skip("set OA_ENDPOINT_VCVARS to vcvars64.bat to build the engine template")
	}
	t.Cleanup(statetest.ProtectTemp())
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	root := filepath.Join(t.TempDir(), "engines", "engine-template")
	packTemplateRoot(t, vcvars, root)

	person, _ := isolatedRuntime(t)
	startInferenceRuntime(t, person)
	tools := buildOpenAbstractions(t)
	cmd := exec.CommandContext(t.Context(), tools, "engine", "check", root, "--json", "--", "--option", "mood=nope")
	cmd.Env = append(os.Environ(), "TMP="+shortTemp(t), "TEMP="+shortTemp(t), "ABSTRACTION_RUNTIME_ENDPOINT="+person.endpoint)
	var out, diagnostics strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &diagnostics
	runErr := cmd.Run()
	var report engineCheckOutput
	if err := json.Unmarshal([]byte(out.String()), &report); err != nil {
		t.Fatalf("engine check --json: %v (%v)\n%s\n%s", err, runErr, out.String(), diagnostics.String())
	}
	var lines strings.Builder
	if err := printEngineCheck(&lines, report); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s%s", lines.String(), diagnostics.String())
	var call engineCase
	for _, c := range report.Cases {
		if c.Case == rootCallCase("engine-template", inference.ChatV3Contract) {
			call = c
		}
	}
	if call.Result != engineFail {
		t.Fatalf("the chat@3 call with a refused setting: %s %s", call.Result, call.Reason)
	}
	for _, want := range []string{"the engine exited before it was ready", "engine-template: there is no mood nope; choose plain or loud"} {
		if !strings.Contains(call.Reason, want) {
			t.Errorf("the failed call's reason lacks %q:\n%s", want, call.Reason)
		}
	}
	if strings.Contains(call.Reason, "did not answer: remote:") {
		t.Errorf("the failed call names the call's outcome instead of the provider's reason:\n%s", call.Reason)
	}
}
