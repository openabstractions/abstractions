package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

// A model host line an earlier version wrote keeps its program, its words
// (a context the Panel chose among them)
// and its hosted models through every models host form until its engine
// package takes it over: `models host --engine PATH` from an earlier
// Setup's start and `models unhost` of a model only that
// line holds each refuse in one sentence and write nothing. `models unhost`
// of a model only that line holds takes it off the line; the line's other
// model and words stay.
func TestModelsHostLeavesTheEarlierModelHostLine(t *testing.T) {
	requireNativeModelHostRegistration(t)
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	program := recordingModelHost(t, t.TempDir())
	t.Setenv("STANDIN_ARGS", filepath.Join(t.TempDir(), "args"))
	engines := t.TempDir()
	earlier, current := filepath.Join(engines, "llama.cpp-b10825", "llama-server.exe"), filepath.Join(engines, "llama.cpp-b10825-oa.1", "llama-server.exe")
	for _, engine := range []string{earlier, current} {
		if err := os.MkdirAll(filepath.Dir(engine), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(engine, []byte("stand-in"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	w := newWaiting(0)
	defer w.stop()
	call, done := w.call()
	registry, err := fixtureMachine(t, options.endpoint).ResolveRegistry(call, client.Requirements{})
	done()
	if err != nil {
		t.Fatal(err)
	}
	call, done = w.call()
	list, err := registry.WithContext(call).Declarations()
	done()
	if err != nil {
		t.Fatal(err)
	}
	hosted := hostedModel{Name: "qwen3.6-35b-a3b", Store: "oa-chat-1", Object: "sha256:945bbf"}
	other := hostedModel{Name: "gemma-4", Store: "oa-chat-1", Object: "sha256:a11ce0"}
	settings := hostSettings{program: identity.CanonicalProgramPath(filepath.Clean(program)), endpoint: "modelhost", engine: earlier, extra: []string{"--ctx-size", "32768"}}
	call, done = w.call()
	change, err := registry.WithContext(call).Declare(list.Revision, wire.Declaration{Name: modelHostName, Program: settings.program,
		Arguments: hostArguments(settings, []hostedModel{hosted, other}, nil), Endpoint: "modelhost", Transport: wire.DeclarationTransportNative,
		Contracts: []string{"abstraction.inference/chat@1"}, Resources: []string{"profile:chat"}, Models: []string{hosted.Name, other.Name}, Activation: wire.ActivationOnDemand})
	done()
	if err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the earlier declaration %+v %v", change, err)
	}
	before, _ := declarationsNamed(t, w, registry)
	if before == nil {
		t.Fatal("the earlier line was not declared")
	}
	same := func(step string) {
		t.Helper()
		after, _ := declarationsNamed(t, w, registry)
		if after == nil || after.Program != before.Program || !slices.Equal(after.Arguments, before.Arguments) ||
			!slices.Equal(after.Models, before.Models) || !slices.Equal(after.Resources, before.Resources) {
			t.Fatalf("after %s the model host line is %+v, was %+v", step, after, *before)
		}
	}

	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s", "--program", program}
	var output, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", append([]string{"--engine", current}, endpoint...), &output, &diagnostics); err == nil ||
		!strings.Contains(diagnostics.String(), "the installed engine package now starts its own") {
		t.Fatalf("models host --engine: %v\n%s", err, diagnostics.String())
	}
	same("models host --engine")

	diagnostics.Reset()
	if err := modelsHostCommand("models unhost", append([]string{hosted.Store + "/" + hosted.Object}, "--endpoint", options.endpoint, "--timeout", "30s"), &output, &diagnostics); err != nil {
		t.Fatalf("models unhost of the earlier line's model: %v\n%s", err, diagnostics.String())
	}
	after, _ := declarationsNamed(t, w, registry)
	// The line lists its models as the registry names them, scoped or not.
	left := slices.DeleteFunc(slices.Clone(before.Models), func(m string) bool { return m == hosted.Name || strings.HasSuffix(m, ":"+hosted.Name) })
	if after == nil || after.Program != before.Program || len(left) != 1 || !slices.Equal(after.Models, left) {
		t.Fatalf("after models unhost the model host line is %+v", after)
	}
	words, kept := readServeArguments(after.Arguments)
	if len(kept) != 1 || kept[0].Store != other.Store || kept[0].Object != other.Object {
		t.Fatalf("models on the line after models unhost: %+v", kept)
	}
	if words.engine != earlier || !slices.Equal(words.extra, settings.extra) {
		t.Fatalf("after models unhost the line's words are %q", after.Arguments)
	}
}

// A 0.9.0 Diffusers line with its own Python, video set and options, and the
// model host line beside it, stay as recorded when the Panel's start runs
// `models host --engine PATH` again.
func TestModelsHostLeavesTheProviderDeclaration(t *testing.T) {
	requireNativeModelHostRegistration(t)
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current shared transport")
	}
	options, _ := isolatedRuntime(t)
	startInferenceRuntime(t, options)
	program := recordingModelHost(t, t.TempDir())
	diffusers := recordingModelHost(t, t.TempDir())
	t.Setenv("STANDIN_ARGS", filepath.Join(t.TempDir(), "args"))
	engine := filepath.Join(t.TempDir(), "llama-server.exe")
	if err := os.WriteFile(engine, []byte("stand-in"), 0o700); err != nil {
		t.Fatal(err)
	}
	w := newWaiting(0)
	defer w.stop()
	call, done := w.call()
	registry, err := fixtureMachine(t, options.endpoint).ResolveRegistry(call, client.Requirements{})
	done()
	if err != nil {
		t.Fatal(err)
	}
	declare := func(d wire.Declaration) {
		t.Helper()
		call, done := w.call()
		defer done()
		list, err := registry.WithContext(call).Declarations()
		if err != nil {
			t.Fatal(err)
		}
		change, err := registry.WithContext(call).Declare(list.Revision, d)
		if err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
			t.Fatalf("declare %s: %+v %v", d.Name, change, err)
		}
	}
	hosted := hostedModel{Name: "qwen3.6-35b-a3b", Store: "oa-chat-1", Object: "sha256:945bbf"}
	settings := hostSettings{program: identity.CanonicalProgramPath(filepath.Clean(program)), endpoint: "modelhost", engine: engine}
	declare(wire.Declaration{Name: modelHostName, Program: settings.program,
		Arguments: hostArguments(settings, []hostedModel{hosted}, nil), Endpoint: "modelhost", Transport: wire.DeclarationTransportNative,
		Contracts: []string{"abstraction.inference/chat@1"}, Resources: []string{"profile:chat"}, Models: []string{hosted.Name}, Activation: wire.ActivationOnDemand})
	// 0.9.0's pytorchArguments for its own Python, a video set and an option.
	recorded := wire.Declaration{Name: pytorchTestName, Program: identity.CanonicalProgramPath(filepath.Clean(diffusers)), Endpoint: pytorchTestName,
		Arguments: []string{"serve", "--endpoint", "{endpoint}", "--resource-endpoint", "my-leases", "--resource", "card:1",
			"--runtime-program", `C:\OA\tools\openabstractions.exe`, "--state", filepath.Join(t.TempDir(), "pytorch"),
			"--python", `D:\py\python.exe`, "--source", `D:\hb\infer`, "--video-model", "hummingbird-xt-i2v",
			"--video-model-option", "decode-dtype=bf16", "--idle", "10m"},
		Transport: wire.DeclarationTransportNative, Contracts: []string{"abstraction.inference/video@1"},
		Resources: []string{"card:1", "profile:video"}, Models: []string{"video:hummingbird-xt-i2v"}, Activation: wire.ActivationOnDemand}
	declare(recorded)
	_, before := declarationsNamed(t, w, registry)
	if before == nil {
		t.Fatal("the recorded line was not declared")
	}

	var output, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", []string{"--engine", engine, "--program", program, "--json", "--endpoint", options.endpoint, "--timeout", "30s"}, &output, &diagnostics); err == nil {
		t.Fatalf("models host --engine: %v\n%s", err, diagnostics.String())
	}
	host, after := declarationsNamed(t, w, registry)
	if host == nil || after == nil || !slices.Equal(host.Arguments, hostArguments(settings, []hostedModel{hosted}, nil)) {
		t.Fatalf("after the start: model host %v, recorded line %v", host, after)
	}
	if after.Program != before.Program || !slices.Equal(after.Arguments, before.Arguments) || !slices.Equal(after.Contracts, before.Contracts) ||
		!slices.Equal(after.Resources, before.Resources) || !slices.Equal(after.Models, before.Models) {
		t.Fatalf("the recorded line changed:\n%+v\nwas\n%+v", *after, *before)
	}
}
