//go:build windows

package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	fwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/client"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	identity "github.com/openabstractions/abstraction-identity"
	inferenceclient "github.com/openabstractions/abstraction-inference/go/client"
	"github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/snapshot"
	"github.com/openabstractions/abstraction-storage-over-local-stores/go/source"
)

// llamaPackage is an installed OpenAbstractions for llama.cpp package root:
// a test build of llamacpp-provider pinned to a stand-in llama-server, the
// stand-in's engine ZIP beside it, and a declaration.json that is the
// package's own declaration with the person's hosted model after it, as the
// takeover leaves the modelhost line.
type llamaPackage struct {
	root, program, model string
	// store and object name the model's file in its store.
	store, object string
	// file is the model's file.
	file string
	// scratch holds the model folder and the store configuration.
	scratch string
}

// personWords are the words a modelhost line carries after
// serve --endpoint {endpoint}: the person's runtime program, hosted model,
// store configuration and state folder.
type personWords func(runtime, model, config, state string) []string

// packageWords are the words the takeover keeps for a package installed on
// a fresh account.
func packageWords(runtime, model, config, state string) []string {
	return []string{"--runtime-program", runtime, "--model", model, "--config", config, "--state", state, "--idle", "10m"}
}

// packageTestModels, when set, is the models.json the staged package root
// holds.
var packageTestModels []byte

// packageConfig, when set, is the person's configuration file the runtime
// of servePackageTurn starts with.
var packageConfig []byte

// packageLoans, when set, links the staged provider's stand-in engine as a
// build that takes model loans.
var packageLoans bool

// packageSequence keeps each staged package's endpoint name its own.
var packageSequence atomic.Int64

// stageLlamaPackage writes the package root into tools' engine packages and a
// store of one model file.
func stageLlamaPackage(t *testing.T, tools string, words personWords) llamaPackage {
	t.Helper()
	module := privateInput(t, "..", "openabstractions-flat", "abstraction-provider-modelhost", "go")
	provider := privateInput(t, "..", "adopters", "llamacpp")
	build := func(dir string, args ...string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), "go", append([]string{"-C", dir, "build", "-buildvcs=false"}, args...)...)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("go build %v: %v\n%s", args, err, out)
		}
	}
	scratch := t.TempDir()
	engine := filepath.Join(scratch, "llama-server.exe")
	build(module, "-o", engine, "./host/testdata/fakeengine")
	program, err := os.ReadFile(engine)
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(tools, enginePackagesDir, "llamacpp")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(root, "llama-standin.zip")
	out, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	zipped := zip.NewWriter(out)
	entry, err := zipped.Create("llama-server.exe")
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
	pin := fmt.Sprintf("%d:%s:%d:%s:bundle", len(zipBytes), sum(zipBytes), len(program), sum(program))
	if packageLoans {
		pin += ":loans"
	}
	providerProgram := filepath.Join(root, "llamacpp-provider.exe")
	links := "-X github.com/openabstractions/abstraction-provider-modelhost/go/modelserver.testEnginePin=" + pin
	build(provider, "-tags", "oa_identitytest", "-ldflags", links, "-o", providerProgram, "./cmd/llamacpp-provider")
	providerProgram = identity.CanonicalProgramPath(filepath.Clean(providerProgram))

	models := filepath.Join(scratch, "models")
	if err := os.MkdirAll(models, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(models, "fixture-chat.gguf"), append([]byte("GGUF"), make([]byte, 2044)...), 0o600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(scratch, "stores.json")
	stores := source.Config{ExtraRoots: []source.ExtraRoot{{Store: "fixture-models", Path: models}}}
	raw, err := json.Marshal(stores)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	isolated := func(string) string { return "" }
	taken := snapshot.Take(source.Env{GOOS: "windows", Home: scratch, Getenv: isolated, Config: stores}, snapshot.Adapters())
	if len(taken.Page.Manifests) != 1 {
		t.Fatalf("the store configuration publishes %d manifests: %+v", len(taken.Page.Manifests), taken.Page.Manifests)
	}
	m := taken.Page.Manifests[0].Manifest

	// The package's declaration, then the person's words and model as the
	// takeover keeps them from the old modelhost line.
	// pack.py places the reviewed llama.cpp manifest in the package root.
	reviewedManifest, err := os.ReadFile(privateInput(t, "..", "adopters", "llamacpp", "manifest", "oa-engine.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), reviewedManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	shipped, err := os.ReadFile(filepath.Join(provider, "manifest", packageDeclarationFile))
	if err != nil {
		t.Fatal(err)
	}
	spec, err := registration.DecodeRegistrationSpec(shipped)
	if err != nil {
		t.Fatal(err)
	}
	const model = "fixture-chat:1b"
	facet := spec.Providers[0]
	facet.Endpoint = fmt.Sprintf("llama-package-%d-%d", os.Getpid(), packageSequence.Add(1))
	self := testProgram(t)
	facet.Arguments = append(facet.Arguments, words(identity.CanonicalProgramPath(self), model+"="+m.Store+"/"+m.ID, config, filepath.Join(scratch, "modelhost-state"))...)
	facet.Models = []registration.ScopedModel{{Modality: "chat", Model: model}}
	merged, err := hostdeclaration.Build(spec.Program, facet, "llama-server", []hostdeclaration.Model{{Name: model, Store: m.Store, Object: m.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, packageDeclarationFile), registration.EncodeRegistrationSpec(&merged), 0o600); err != nil {
		t.Fatal(err)
	}
	if packageTestModels != nil {
		if err := os.WriteFile(filepath.Join(root, "models.json"), packageTestModels, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	pinRootFiles(t, root)
	return llamaPackage{root: root, program: providerProgram, model: model, store: m.Store, object: m.ID,
		file: filepath.Join(models, "fixture-chat.gguf"), scratch: scratch}
}

// TestLlamaPackageServesChat starts the real runtime with an installed
// OpenAbstractions for llama.cpp package and no modelhostd in its tools
// folder. The package's provider registers with no question, stages its
// engine from the ZIP in its own root, lists the hosted model and answers one
// chat turn.
func TestLlamaPackageServesChat(t *testing.T) { servePackageChat(t, packageWords) }

// TestLlamaPackageServesOldLines starts the package with the words of a
// modelhost line that 0.9.0 and 0.9.1-preview.23 wrote (serve/models_host.go
// hostArguments at those releases), as the takeover carries them after the
// package's own leading words. The --engine of an earlier llama.cpp build is
// ignored, a refused --engine-arg is dropped, and the provider serves the
// same model from the engine in its own package.
func TestLlamaPackageServesOldLines(t *testing.T) {
	old := func(engine string) personWords {
		return func(runtime, model, config, state string) []string {
			return []string{"--engine", engine, "--resource", "card:0", "--runtime-program", runtime,
				"--key-wrap", "credentials-v1", "--idle", "10m", "--state", state,
				"--engine-arg", "--no-mmap", "--config", config, "--model", model}
		}
	}
	for name, engine := range map[string]string{
		"0.9.0":           `C:\Users\person\AppData\Local\OpenAbstractions\engines\llama.cpp-b10825\llama-server.exe`,
		"0.9.1-preview23": `C:\Users\person\AppData\Local\OpenAbstractions\engines\llama.cpp-b13171-oa.2\llama-server.exe`,
	} {
		t.Run(name, func(t *testing.T) { servePackageChat(t, old(engine)) })
	}
}

// TestLlamaPackageServesChatBesideVideoWords starts the package with
// 0.9.0's video words still on its line, as they stay until the picture
// package takes them. The llama.cpp package has no video part: its provider
// serves chat and leaves the words on the line.
func TestLlamaPackageServesChatBesideVideoWords(t *testing.T) {
	servePackageChat(t, func(runtime, model, config, state string) []string {
		return append(packageWords(runtime, model, config, state), "--video-model", "fastwan2.2-ti2v-5b")
	})
}

func servePackageChat(t *testing.T, words personWords) {
	tools, pkg := installLlamaPackage(t, words)
	servePackageTurn(t, tools, pkg)
}

// installLlamaPackage stages the package in a fresh installation folder,
// signed by the runtime signer, with product standing.
func installLlamaPackage(t *testing.T, words personWords) (string, llamaPackage) {
	// The provider's state folder proves its engine record only under a
	// protected DACL, as an account's provider state has.
	t.Cleanup(statetest.ProtectTemp())
	tools, _ := newInstallationDir(t)
	savedMachine, savedUser, savedImage := standingInstallFolders, standingUserInstallFolder, standingPackageImage
	t.Cleanup(func() {
		standingInstallFolders, standingUserInstallFolder, standingPackageImage = savedMachine, savedUser, savedImage
	})
	pkg := stageLlamaPackage(t, tools, words)
	standingInstallFolders = func() []string { return nil }
	standingUserInstallFolder = func() string { return tools }
	standingPackageImage = func(candidate string, protected bool) bool { return identity.SamePathName(candidate, pkg.program) }
	// The OpenAbstractions signer signs its own llama.cpp package.
	signedByRuntimeSigner(t, pkg.program)
	imageIsOurs(t, true)
	return tools, pkg
}

// servePackageTurn starts the real runtime over tools, waits for the
// package's model host, lists its model and answers one chat turn.
func servePackageTurn(t *testing.T, tools string, pkg llamaPackage) string {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(tools, "modelhostd.exe")); err == nil {
		t.Fatal("the tools folder holds modelhostd.exe")
	}

	options, _ := isolatedRuntime(t)
	if packageConfig != nil {
		// The person's settings, written before the runtime starts.
		folder := filepath.Join(options.stateDir, "config")
		if err := os.MkdirAll(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "config.json"), packageConfig, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	startInferenceRuntime(t, options)
	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "120s"}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var logs, diagnostics strings.Builder
		logsErr := logsCommand(append(endpoint[:2:2], "--timeout", "20s"), &logs, &diagnostics)
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.Contains(strings.ToLower(line), "modelhost") || strings.Contains(line, "engine package") {
				t.Log(line)
			}
		}
		t.Logf("logs: %v %s", logsErr, diagnostics.String())
	})
	awaitProviderState(t, options.endpoint, modelHostName, "the package's model host", func(state fwire.DeclarationState, listed bool) (bool, string) {
		if listed && state.Readiness == fwire.DeclarationReadinessDisabled {
			return false, "the model host is disabled: " + state.Why
		}
		return listed && (state.Readiness == fwire.DeclarationReadinessReady || state.Readiness == fwire.DeclarationReadinessIdle), ""
	})

	if !packageLists(t, options.endpoint, pkg.model) {
		t.Fatalf("models hosts does not list %s", pkg.model)
	}
	packageAnswers(t, options.endpoint, pkg.model)
	return options.endpoint
}

// packageLists reports whether models hosts lists model.
func packageLists(t *testing.T, endpoint, model string) bool {
	t.Helper()
	var hosts, diagnostics strings.Builder
	if err := modelsCommand([]string{"hosts", "--endpoint", endpoint, "--timeout", "120s"}, &hosts, &diagnostics); err != nil {
		t.Fatalf("models hosts: %v\n%s", err, diagnostics.String())
	}
	return strings.Contains(hosts.String(), model)
}

// packageAnswers asks model one chat turn through the runtime.
func packageAnswers(t *testing.T, endpoint, model string) {
	t.Helper()
	reply := packageTurn(t, endpoint, model, "Say hi.")
	if reply.Outcome != inferenceclient.ReplyOutcomeCompleted || replyText(reply) == "" {
		t.Fatalf("the turn read %s %s, text %q", reply.Outcome, reply.Reason, replyText(reply))
	}
	t.Logf("the package's provider answered %q", replyText(reply))
}

// packageTurn asks model one chat turn of text through the runtime, asking
// again while the engine is still activating.
func packageTurn(t *testing.T, endpoint, model, text string) inferenceclient.Reply {
	t.Helper()
	options := struct{ endpoint string }{endpoint}
	pkg := struct{ model string }{model}
	self := testProgram(t)
	setCompleteRule(t, options.endpoint, identity.NormalizeSubjectProgram(self), modelHostName, true)
	chat, err := client.New(options.endpoint).ResolveInferenceChat(t.Context(), client.Requirements{})
	if err != nil {
		t.Fatal(err)
	}
	// The first turn may find the engine still activating; it asks again
	// on that answer until the test's deadline.
	type turn struct {
		reply inferenceclient.Reply
		err   error
	}
	got := startPastActivation(t, func() turn {
		reply, err := chat1Complete(t.Context(), chat, inferenceclient.Request{Model: pkg.model, Options: &inferenceclient.Options{MaxOutput: 16},
			Messages: []inferenceclient.Message{{Role: inferenceclient.RoleUser, Parts: []inferenceclient.Part{{Kind: inferenceclient.PartKindText, Text: text}}}}})
		return turn{reply, err}
	}, func(r turn) bool {
		return r.err == nil && r.reply.Outcome == inferenceclient.ReplyOutcomeUnavailable && strings.HasPrefix(r.reply.Reason, "activating:")
	})
	if got.err != nil {
		t.Errorf("complete: %v", got.err)
	}
	return got.reply
}

// The Panel's Unhost and Host on the package line the takeover leaves from
// a 0.9.0 modelhost line: each runs models unhost or host with --plan and
// the edit is written as the Panel writes it. The unhosted model leaves the
// list; hosted again it is listed and answers one turn through the
// package's model server.
func TestThePanelHostsThroughTheTakenOverPackage(t *testing.T) {
	ninetyZero := func(runtime, model, config, state string) []string {
		return []string{"--engine", `C:\Users\person\AppData\Local\OpenAbstractions\engines\llama.cpp-b10825\llama-server.exe`,
			"--resource", "card:0", "--runtime-program", runtime, "--key-wrap", "credentials-v1", "--idle", "10m", "--state", state,
			"--engine-arg", "--no-mmap", "--config", config, "--model", model}
	}
	tools, pkg := installLlamaPackage(t, ninetyZero)
	endpoint := servePackageTurn(t, tools, pkg)
	// Setup's inventory provider reads the model folder, as on the person's
	// installation; models host reads the file's format through it.
	addListedInventorySource(t, endpoint, pkg)
	words := []string{"--endpoint", endpoint, "--timeout", "120s"}
	panel := func(command string, args ...string) {
		t.Helper()
		var plan, diagnostics bytes.Buffer
		if err := modelsHostCommand(command, append(append([]string{"--plan"}, words...), args...), &plan, &diagnostics); err != nil {
			t.Fatalf("%s --plan: %v\n%s", command, err, diagnostics.String())
		}
		applyPackagePlan(t, endpoint, plan.Bytes())
	}
	panel("models unhost", pkg.store+"/"+pkg.object)
	if packageLists(t, endpoint, pkg.model) {
		t.Fatal("the unhosted model is still listed")
	}
	panel("models host", "--as", pkg.model, pkg.store+"/"+pkg.object)
	if !packageLists(t, endpoint, pkg.model) {
		t.Fatal("the hosted model is not listed")
	}
	packageAnswers(t, endpoint, pkg.model)
}

// pinRootFiles rewrites root's oa-engine.json with package_files that pin
// the root's declaration.json and models.json as they are now, and lets the
// catalogue entry of its name pin that manifest as an earlier one, as
// engine install writes a root whose files the catalogue binds.
func pinRootFiles(t *testing.T, root string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, enginePackageManifest))
	if err != nil {
		t.Fatal(err)
	}
	m, err := engine.Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	m.PackageFiles = map[string]string{}
	for _, name := range []string{packageDeclarationFile, packageOffersFile} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		m.PackageFiles[name] = hex.EncodeToString(sum[:])
	}
	pinned := engine.Encode(m)
	if err := os.WriteFile(filepath.Join(root, enginePackageManifest), pinned, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(pinned)
	saved := engineCatalog
	t.Cleanup(func() { engineCatalog = saved })
	engineCatalog = slices.Clone(saved)
	for i := range engineCatalog {
		if engineCatalog[i].Name == m.Name {
			engineCatalog[i].EarlierManifestSHA256 = append(slices.Clone(engineCatalog[i].EarlierManifestSHA256), hex.EncodeToString(sum[:]))
		}
	}
}
