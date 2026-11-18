package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/client"
	identity "github.com/openabstractions/abstraction-identity"
)

// Owner's preview .5, 2026-12-05: after the upgrade to the b10825-oa.1 pin
// the Presenter's start duty runs `models host --engine PATH` with no
// object, and the command refused it as a flag mistake; the hosted models
// stayed on the b10825 folder and every local chat answered engine:none.
// The command declares the hosted models again with the named engine and
// keeps them; with nothing hosted it refuses and writes nothing.
func TestModelsHostWithOnlyAnEngineDeclaresTheHostedModelsAgain(t *testing.T) {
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

	w := newWaiting(30 * time.Second)
	defer w.stop()
	call, done := w.call()
	registry, err := client.New(options.endpoint).ResolveRegistry(call, client.Requirements{})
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
	// The declaration as the earlier version wrote it, on the earlier pin's folder.
	hosted := hostedModel{Name: "qwen3.6-35b-a3b", Store: "oa-chat-1", Object: "sha256:945bbf"}
	settings := hostSettings{program: identity.CanonicalProgramPath(filepath.Clean(program)), endpoint: "modelhost", engine: earlier}
	call, done = w.call()
	change, err := registry.WithContext(call).Declare(list.Revision, wire.Declaration{Name: modelHostName, Program: settings.program,
		Arguments: hostArguments(settings, []hostedModel{hosted}, nil), Endpoint: "modelhost", Transport: wire.DeclarationTransportNative,
		Contracts: []string{"abstraction.inference/chat@1"}, Resources: []string{"profile:chat"}, Models: []string{hosted.Name}, Activation: wire.ActivationOnDemand})
	done()
	if err != nil || change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("the earlier declaration %+v %v", change, err)
	}

	endpoint := []string{"--endpoint", options.endpoint, "--timeout", "30s", "--program", program}
	var output, diagnostics bytes.Buffer
	if err := modelsHostCommand("models host", append([]string{"--engine", current}, endpoint...), &output, &diagnostics); err != nil {
		t.Fatalf("models host --engine: %v\n%s", err, diagnostics.String())
	}
	d, _ := declarationsNamed(t, w, registry)
	if d == nil {
		t.Fatal("the model host was withdrawn")
	}
	read, models := readHostDeclaration(wire.DeclarationList{Declarations: []wire.DeclarationState{{Declaration: *d}}})
	if read.engine != current || !slices.Equal(models, []hostedModel{hosted}) {
		t.Fatalf("declared again with engine %q and models %+v, want %q and %+v", read.engine, models, current, hosted)
	}

	// With nothing hosted the command refuses and declares nothing.
	output.Reset()
	diagnostics.Reset()
	if err := modelsHostCommand("models unhost", append([]string{hosted.Store + "/" + hosted.Object}, endpoint...), &output, &diagnostics); err != nil {
		t.Fatalf("models unhost: %v\n%s", err, diagnostics.String())
	}
	err = modelsHostCommand("models host", append([]string{"--engine", current}, endpoint...), &output, &diagnostics)
	var exit *exitError
	if !errors.As(err, &exit) || exit.code != exitRefusedCall {
		t.Fatalf("models host --engine with nothing hosted: %v", err)
	}
	if d, _ := declarationsNamed(t, w, registry); d != nil {
		t.Fatalf("a model host was declared with nothing hosted: %+v", d)
	}
}
