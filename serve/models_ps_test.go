package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"

	router "github.com/openabstractions/abstraction-router/go"
)

// residentOllama is a fake Ollama holding one model loaded: /api/ps reports
// its size in memory and when Ollama unloads it.
func residentOllama(t *testing.T, expires time.Time) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"models":[{"name":"fixture-chat:1b"},{"name":"fixture-idle:3b"}]}`))
	})
	mux.HandleFunc("/api/ps", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"models":[{"name":"fixture-chat:1b","model":"fixture-chat:1b","size":%d,"size_vram":%d,"expires_at":%q}]}`,
			int64(5)<<30, int64(5)<<30, expires.Format(time.RFC3339Nano))
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// models ps, run as the CLI against a test-home runtime whose declared
// Ollama holds a model loaded, prints that model with its host, size and
// unload time from the router's Hosts residents (ruling 26, MODELS-PS-VIEW).
// Ollama reports no card and no last use, so those columns read -, and a
// model it holds but has not loaded is not listed.
func TestModelsPsPrintsTheRuntimesResidentModel(t *testing.T) {
	expires := time.Now().Add(4*time.Minute + 30*time.Second)
	upstream := residentOllama(t, expires)
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": upstream.URL})
	t.Cleanup(func() { declarationEnv = saved })
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceHostsFile), `{"declared":true}`)
	startInferenceRuntime(t, options)
	self := testProgram(t)
	run := func(extra ...string) string {
		t.Helper()
		var output, diagnostics bytes.Buffer
		args := append([]string{"ps", "--fresh", "--endpoint", options.endpoint, "--runtime-program", self, "--timeout", "30s"}, extra...)
		if err := modelsCommand(args, &output, &diagnostics); err != nil {
			t.Fatalf("models %s: %v\n%s", strings.Join(args, " "), err, diagnostics.String())
		}
		return output.String()
	}

	// The unload time counts down from the moment the command reads it, so
	// the row's time lies between the time left before and after the run.
	longest := time.Until(expires).Round(time.Second)
	text := run()
	shortest := time.Until(expires).Round(time.Second)
	t.Logf("models ps:\n%s", text)
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "MODEL HOST CARD SIZE IDLE UNTIL" {
		t.Fatalf("models ps printed %q", text)
	}
	row := strings.Fields(lines[1])
	if len(row) != 9 || row[0] != "fixture-chat:1b" || row[1] != "ollama" || row[2] != "-" ||
		row[3] != "5.00" || row[4] != "GiB" || row[5] != "-" || row[6] != "in" {
		t.Fatalf("models ps row %q", lines[1])
	}
	if until, err := time.ParseDuration(row[7] + row[8]); err != nil || until < shortest || until > longest {
		t.Fatalf("models ps row %q: until %v, want %v to %v: %v", lines[1], until, shortest, longest, err)
	}

	var listed []residentOutput
	if err := json.Unmarshal([]byte(run("--json")), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Model != "fixture-chat:1b" || listed[0].Host != "ollama" || listed[0].Bytes != 5<<30 ||
		len(listed[0].Cards) != 0 || listed[0].LastUsed != "" {
		t.Fatalf("models ps --json %+v", listed)
	}
	if at, err := time.Parse(time.RFC3339Nano, listed[0].UnloadAt); err != nil || at.Sub(expires).Abs() > time.Millisecond {
		t.Fatalf("unload_at %q, want %s: %v", listed[0].UnloadAt, expires, err)
	}
}

// The table reads each fact the host reported and - for the rest: the model
// host's card, size, idle time since its last use and the time until its
// idle unload.
func TestPrintResidentsReadsIdleAndUntil(t *testing.T) {
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	err := printResidents(&out, []residentOutput{
		{Model: "qwen3.6-35b-a3b", Host: "modelhost", Cards: []string{"card:0"}, Bytes: 21 << 30,
			LastUsed: now.Add(-90 * time.Second).Format(time.RFC3339Nano), UnloadAt: now.Add(3*time.Minute + 30*time.Second).Format(time.RFC3339Nano)},
		{Model: "gone-soon", Host: "modelhost", LastUsed: now.Add(-2 * time.Hour).Format(time.RFC3339Nano), UnloadAt: now.Add(-time.Second).Format(time.RFC3339Nano)},
		{Model: "fixture-chat:1b", Host: "ollama"},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"MODEL HOST CARD SIZE IDLE UNTIL",
		"qwen3.6-35b-a3b modelhost card:0 21.00 GiB 1m 30s in 3m 30s",
		"gone-soon modelhost - - 2h 0m now",
		"fixture-chat:1b ollama - - - -",
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != len(want) {
		t.Fatalf("printed %q", out.String())
	}
	for i, line := range lines {
		if got := strings.Join(strings.Fields(line), " "); got != want[i] {
			t.Errorf("line %d = %q, want %q", i, got, want[i])
		}
	}
	out.Reset()
	if err := printResidents(&out, nil, now); err != nil || out.String() != "no model is loaded\n" {
		t.Fatalf("empty table printed %q: %v", out.String(), err)
	}
}

// models ps, run as the CLI against a runtime whose router reads OA's model
// host, prints the card the model's lease holds, its size, the time since
// its last use and the time until its idle unload. The model host here is a
// native chat leaf stating one loaded model and its holder facts on Describe,
// the way modelhostd does (MODELHOST-H10); the runtime's router reads it
// through the authenticated native transport.
func TestModelsPsPrintsTheModelHostsCardAndIdleTime(t *testing.T) {
	if err := identity.CanEver(listen.Program); err != nil || runtime.GOOS == "darwin" {
		t.Skip("Program proof unavailable")
	}
	exe := testProgram(t)
	program := identity.CanonicalProgramPath(filepath.Clean(exe))
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	principal := identity.User{Kind: "posix", UID: os.Getuid()}
	if runtime.GOOS == "windows" {
		principal = identity.User{Kind: "windows", SID: current.Uid}
	}
	provider, err := inference.New(inference.Config{Router: router.New(),
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "applied"
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.Close() })
	leafEndpoint := testPipe("oa-models-ps", "modelhost")
	if runtime.GOOS != "windows" {
		leafEndpoint = filepath.Join(shortSocketDir(t), "m")
	}
	leafRelease, err := listen.UseTestRuntimeLeaf(leafEndpoint)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(leafRelease)
	leaf, err := inferenceservice.ListenDesignatedLeaf(provider, inference.ExecutionThisComputer, program)
	if err != nil {
		t.Fatal(err)
	}
	lastUsed := time.Now().Add(-90 * time.Second)
	leaf.Residents = func() []string { return []string{"qwen3-8b"} }
	leaf.ResidentModels = func() []router.ResidentModel {
		return []router.ResidentModel{{Model: "qwen3-8b", Cards: []string{"card:0"}, Bytes: 6 << 30,
			LastUsed: lastUsed, UnloadAt: lastUsed.Add(5 * time.Minute)}}
	}
	leafCtx, stopLeaf := context.WithCancel(context.Background())
	leafDone := make(chan error, 1)
	go func() { leafDone <- leaf.Serve(leafCtx) }()
	t.Cleanup(func() { stopLeaf(); <-leafDone })

	native, err := router.NewNative("modelhost", leafEndpoint, listen.ServerExpectation{Principal: principal, Program: program},
		[]string{"qwen3-8b", "qwen3-0.6b"}, []string{router.ProfileChat})
	if err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	routerEndpoint := testPipe("oa-models-ps", "router")
	if runtime.GOOS != "windows" {
		routerEndpoint = filepath.Join(shortSocketDir(t), "r")
	}
	config := host.Options{Endpoint: options.endpoint, LogEndpoint: options.logEndpoint, ConfigEndpoint: options.configEndpoint,
		ConfigWithoutMachine: true, Router: router.New(native), RouterEndpoint: routerEndpoint,
		RouterPolicy: func(context.Context, *identity.Peer, string, string) error { return nil },
		Sink:         remoteTestSink(func(logstore.Record) error { return nil })}
	config.ConfigStore, config.ConfigUserKey = isolatedConfigStore(t.TempDir())
	served, err := host.Listen(config)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- served.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		served.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})

	var output, diagnostics bytes.Buffer
	args := []string{"ps", "--fresh", "--endpoint", options.endpoint, "--runtime-program", exe, "--timeout", "30s"}
	if err := modelsCommand(withRuntimeProgram(t, args), &output, &diagnostics); err != nil {
		t.Fatalf("models ps: %v\n%s", err, diagnostics.String())
	}
	t.Logf("models ps:\n%s", output.String())
	lines := strings.Split(strings.TrimRight(output.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("models ps printed %q", output.String())
	}
	row := strings.Fields(lines[1])
	if len(row) != 10 || row[0] != "qwen3-8b" || row[1] != "modelhost" || row[2] != "card:0" || row[3] != "6.00" ||
		!strings.HasPrefix(row[5], "1m") || row[7] != "in" || !strings.HasPrefix(row[8], "3m") {
		t.Fatalf("models ps row %q", lines[1])
	}
}

// models unload, run as the CLI against a test-home runtime, finds the host
// from the router's residents: a model the host holds without loading it is
// refused as not loaded, and nothing is asked of residents@1.
func TestModelsUnloadNamesAModelThatIsNotLoaded(t *testing.T) {
	upstream := residentOllama(t, time.Now())
	options, _ := isolatedRuntime(t)
	saved := declarationEnv
	declarationEnv = fixtureDeclarations(nil, map[string]string{"OLLAMA_HOST": upstream.URL})
	t.Cleanup(func() { declarationEnv = saved })
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceHostsFile), `{"declared":true}`)
	startInferenceRuntime(t, options)
	self := testProgram(t)
	var err error
	// Each command waits at most a share of the test's own time.
	wait := "0"
	if deadline, ok := t.Deadline(); ok {
		wait = (time.Until(deadline) / 4).Round(time.Second).String()
	}
	var ps, output, diagnostics bytes.Buffer
	if err := modelsCommand([]string{"ps", "--fresh", "--endpoint", options.endpoint, "--runtime-program", self, "--timeout", wait}, &ps, &diagnostics); err != nil {
		t.Fatalf("models ps: %v\n%s", err, diagnostics.String())
	}
	err = modelsCommand([]string{"unload", "fixture-idle:3b", "--endpoint", options.endpoint, "--runtime-program", self, "--timeout", wait}, &output, &diagnostics)
	exit := assertExit(t, err, oasetup.ExitRefusedCall, "unload of a model that is not loaded")
	if !strings.Contains(exit.Error(), "not_loaded") {
		t.Fatalf("models unload: %v", exit)
	}
}
