//go:build windows

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/supervision"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-provider-kit/go/enginehttp"
	router "github.com/openabstractions/abstraction-router/go"
)

type registeredLocalHostFixture struct {
	Endpoint, Runtime, Impostor, State string
}

const registeredLocalHostFixtureEnv = "OA_TEST_REGISTERED_LOCAL_HOST_FIXTURE"

// Match the existing supervised connector fixtures' five-second force window.
const registeredLocalHostForceWindow = 5 * time.Second

func TestWindowsRegisteredLocalHostUsesKeptSessionAndVerifiesListener(t *testing.T) {
	if !identity.LoopbackCeiling().Bindable {
		t.Fatal("this qualification requires native Windows loopback Program proof")
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	fixtureDir := t.TempDir()
	run := newUnsignedRun(t, "ComfyUI fixture")
	run.program = copyTestBinaryTo(t, fixtureDir, "registered-local-host")
	run.subject.Program = identity.NormalizeSubjectProgram(run.program)
	manifest := registration.EncodeManifest(&registration.Manifest{Version: "applications@3", Name: "comfyui", Title: "ComfyUI fixture",
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"}})
	stampApplicationManifestFixture(t, run.program, manifest)
	run.register(t)
	run.keep(t)

	endpoint := mustProviderEndpoint(t, "windows-registered-local-host")
	host, err := listenApplications(endpoint, run.d, run.d.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	host.v3 = &applicationV3Gateway{directory: run.d}
	serving := make(chan error, 1)
	go func() { serving <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serving:
			if err != nil {
				t.Error(err)
			}
		case <-testWait(t):
			t.Error("the Applications listener did not stop")
		}
	})
	// This unrelated listener belongs to the test's runtime process. It is
	// outside the kept child's ancestry and should never receive an HTTP call.
	impostor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the unverified listener received HTTP")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer impostor.Close()
	runtime, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := registeredLocalHostFixture{Endpoint: endpoint, Runtime: runtime, Impostor: impostor.URL, State: fixtureDir}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	in, commands, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	defer commands.Close()
	process, err := supervision.Start(ctx, supervision.Options{
		Executable:   run.program,
		Args:         []string{"-test.run=^TestWindowsRegisteredLocalHostFixtureProcess$"},
		Env:          append(os.Environ(), registeredLocalHostFixtureEnv+"="+string(raw)),
		Dir:          fixtureDir,
		Stdin:        in,
		Stdout:       os.Stdout,
		Stderr:       os.Stderr,
		ForceTimeout: registeredLocalHostForceWindow,
	})
	if err != nil {
		t.Fatal(err)
	}
	in.Close()
	type result struct {
		code int
		err  error
	}
	var child result
	done := make(chan struct{})
	go func() {
		defer close(done)
		child.code, child.err = process.Wait()
	}()
	defer func() {
		// Close the control pipe before waiting for this test's whole tree.
		commands.Close()
		select {
		case <-done:
			if child.code != 0 || child.err != nil {
				t.Errorf("the kept helper exited: %d, %v", child.code, child.err)
			}
		case <-testWait(t):
			if err := process.Stop(); err != nil {
				t.Error(err)
			}
			select {
			case <-done:
			case <-time.After(registeredLocalHostForceWindow):
				t.Error("the owned helper did not stop after forced shutdown")
			}
			t.Error("the owned helper did not stop after its pipe closed")
		}
	}()
	readMarker := func(name string) string {
		t.Helper()
		var value string
		eventuallyInTest(t, name, func() bool {
			select {
			case <-done:
				t.Fatalf("the kept helper exited before %s: %d, %v", name, child.code, child.err)
			default:
			}
			bytes, err := os.ReadFile(filepath.Join(fixtureDir, name))
			value = strings.TrimSpace(string(bytes))
			return err == nil && value != ""
		})
		return value
	}
	base := readMarker("declared")
	providerDir := t.TempDir()
	providers := &runtimeProviders{dir: providerDir, disabledPath: filepath.Join(providerDir, "disabled.json"),
		registrationDirectory: func() *applicationDirectory { return run.d }, report: func(err error) { t.Error(err) }}
	files := providers.hostFilesObserved(ctx, nil)
	if len(files) != 1 || files[0].applicationHost == nil || files[0].Declaration.Name != "comfyui" || files[0].Declaration.Host.Base != base {
		t.Fatalf("the runtime did not project the connection-owned host: %+v", files)
	}
	client, err := providers.localInferenceHTTP(ctx, &router.Host{Base: base, BindingID: files[0].bindingID()})
	if err != nil {
		t.Fatal(err)
	}
	readModels := func() (*http.Response, error) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
		if err != nil {
			t.Fatal(err)
		}
		return client.Do(request)
	}
	response, err := readModels()
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || !strings.Contains(string(body), "fixture-chat:1b") {
		t.Fatalf("the authenticated descendant listener did not answer: %d %q %v", response.StatusCode, body, err)
	}
	if _, err := commands.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	readMarker("session-ended")
	eventuallyInTest(t, "withdraw the declared host after the actual session closes", func() bool {
		return len(providers.hostFilesObserved(ctx, nil)) == 0
	})
	if response, err := readModels(); !errors.Is(err, enginehttp.ErrEnginePeer) {
		if response != nil {
			response.Body.Close()
		}
		t.Fatalf("the earlier client kept authority after its session closed: %v", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		t.Fatal(err)
	}
	probe := http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	response, err = probe.Do(request)
	if err != nil {
		t.Fatalf("the fixture listener stopped alongside its Applications session: %v", err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the still-running fixture listener returned %d", response.StatusCode)
	}
}

func TestWindowsRegisteredLocalHostFixtureProcess(t *testing.T) {
	raw := os.Getenv(registeredLocalHostFixtureEnv)
	if raw == "" {
		return
	}
	var fixture registeredLocalHostFixture
	if err := json.Unmarshal([]byte(raw), &fixture); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	transport := listen.FrameClient{Endpoint: fixture.Endpoint,
		Server: &listen.ServerExpectation{Principal: principal, Program: fixture.Runtime}, MaxFrame: 1 << 20}
	session, err := transport.OpenSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := applications.NewApplicationsClient(localHostFixtureExchange(func(frame []byte) ([]byte, error) {
		return session.ExchangeFrameContext(ctx, frame)
	}))
	declaration := applications.LocalHostDeclaration{Base: fixture.Impostor, Profiles: []string{router.ProfileImage}}
	if out, err := client.DeclareLocalHost(declaration); err != nil || out.Outcome != applications.OutcomeForbidden || out.Reason != "engine:unverified:comfyui" {
		t.Fatalf("an unrelated listener claimed the kept app's session: %+v %v", out, err)
	}
	engine := startGatewayEngine(t)
	declaration.Base = engine.base
	if out, err := client.DeclareLocalHost(declaration); err != nil || out.Outcome != applications.OutcomeApplied {
		t.Fatalf("the kept app could not report its actual descendant's listener: %+v %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(fixture.State, "declared"), []byte(engine.base), 0o600); err != nil {
		t.Fatal(err)
	}
	var command [1]byte
	if _, err := io.ReadFull(os.Stdin, command[:]); err != nil {
		t.Fatal(err)
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.State, "session-ended"), []byte("closed"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The engine remains available until the parent has tried its old binding.
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}
