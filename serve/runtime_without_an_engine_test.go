package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
	router "github.com/openabstractions/abstraction-router/go"
)

// composeEngineFreeRuntime composes the runtime's inference side with no
// engine declared and a running Ollama stand-in, serves it until the test
// ends, and returns it with every line it reported.
func composeEngineFreeRuntime(t *testing.T, ollama *standInHost) (*runtimeInference, func() []string) {
	t.Helper()
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": ollama.server.URL})
	t.Cleanup(func() { declarationEnv = saved })
	inference := filepath.Join(options.stateDir, "inference")
	if err := os.MkdirAll(inference, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inference, inferenceHostsFile), []byte(`{"declared":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	rightsState, err := composeRights(options)
	closeRightsAtCleanup(t, rightsState)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var lines []string
	report := func(err error) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, err.Error())
	}
	reported := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(lines)
	}
	credentials, err := composeCredentials(options, rightsState, report)
	if runtime.GOOS == "darwin" && errors.Is(err, identity.ErrNotProven) {
		t.Skip("the composed runtime requires Program proof")
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(credentials.close)
	composed, err := composeInference(t.Context(), options, credentials, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { composed.Close() })
	if err := os.MkdirAll(composed.providers.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := composed.providers.adoptHostsBeforeReady(t.Context(), func(err error) { t.Log(err) }); err != nil {
		t.Fatal(err)
	}
	serveModelListRuntime(t, composed)
	return composed, reported
}

// A runtime with no engine package lists and serves what needs none: a
// running Ollama's models. A chat, picture or video request for a model no
// engine here holds gets a routing refusal. Reading the hosts again and
// re-reading the programs adds no log line and reads no host beyond the
// listing each refresh asks for.
func TestARuntimeWithoutAnEngineServesWhatNeedsNone(t *testing.T) {
	ollama := newStandInHost(t, "fixture-chat:1b")
	composed, reported := composeEngineFreeRuntime(t, ollama)
	if err := composed.operator.refreshHosts(t.Context()); err != nil {
		t.Log(err)
	}
	families, _, err := composed.router.ModelsContext(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	var listed []string
	for _, f := range families {
		for _, a := range f.Names {
			listed = append(listed, a.Host+"/"+a.Name)
		}
	}
	if !slices.ContainsFunc(listed, func(n string) bool { return strings.HasSuffix(n, "/fixture-chat:1b") }) {
		t.Fatalf("the running Ollama's model is not listed: %v", listed)
	}
	for _, request := range []router.Request{
		{Profile: router.ProfileChat, Model: "fixture-chat:1b", Fresh: true},
	} {
		if d, _, err := composed.router.RouteContext(t.Context(), request); err != nil || d.Host == "" {
			t.Fatalf("%s %s needs no engine and takes no route: %+v %v", request.Profile, request.Model, d, err)
		}
	}
	for _, request := range []router.Request{
		{Profile: router.ProfileChat, Model: "qwen3.6-35b-a3b", Fresh: true},
		{Profile: router.ProfileImage, Model: "z-image-turbo", Fresh: true},
		{Profile: router.ProfileVideo, Model: "ltx-2.5", Fresh: true},
	} {
		d, _, err := composed.router.RouteContext(t.Context(), request)
		if err == nil && d.Host != "" {
			t.Fatalf("%s %s routes without an engine: %+v", request.Profile, request.Model, d)
		}
	}

	before, listings := len(reported()), ollama.listings.Load()
	const rounds = 3
	for range rounds {
		composed.providers.recheckProgramsContext(t.Context())
		if err := composed.operator.refreshHosts(t.Context()); err != nil {
			t.Log(err)
		}
	}
	if added := reported()[before:]; len(added) != 0 {
		t.Fatalf("an engine-free runtime repeats log lines: %q", added)
	}
	if got := ollama.listings.Load() - listings; got > rounds {
		t.Fatalf("%d refreshes read the Ollama server %d times", rounds, got)
	}
}
