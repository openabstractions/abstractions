package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	legacy "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/appmodel"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

type localHostFixtureExchange func([]byte) ([]byte, error)

func (exchange localHostFixtureExchange) ExchangeFrame(frame []byte) ([]byte, error) {
	return exchange(frame)
}

// The fixture writes an existing kept registration before bringing up the
// ordinary authenticated Applications endpoint. Each test owns its endpoint.
func startNativeKeptLocalHostFixture(t *testing.T, parent context.Context, endpoint string) (*applicationDirectory, listen.FrameClient) {
	t.Helper()
	return startNativeLocalHostFixture(t, parent, endpoint, "")
}

// startNativeLocalHostFixture keeps the registration for keptProgram, or for
// the test executable when keptProgram is empty.
func startNativeLocalHostFixture(t *testing.T, parent context.Context, endpoint, keptProgram string) (*applicationDirectory, listen.FrameClient) {
	t.Helper()
	skipWithoutProgramProof(t, endpoint)
	principal, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := principal.Account()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program = identity.CanonicalProgramPath(program)
	if keptProgram == "" {
		keptProgram = program
	}
	directory := chooserStateDirectory(t, t.TempDir())
	directory.owner = account
	descriptor, file := registration1459File(t, "comfyui", keptProgram, "ComfyUI")
	file.Raw = registration.EncodeManifest(&registration.Manifest{
		Version: "applications@3", Name: descriptor.Name, Title: descriptor.Title,
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
	})
	file.Digest = applicationV3Hash(file.Raw)
	if got := directory.publishApplicationV3(parent, descriptor, file, "operator", ""); got.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("publish kept app: %+v", got)
	}
	if owner, _, err := directory.keptEngineOwner(parent, keptProgram); err != nil || owner.name != descriptor.Name {
		t.Fatalf("kept application: %+v %v", owner, err)
	}
	host, err := listenApplications(endpoint, directory, account, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	host.v3 = &applicationV3Gateway{directory: directory}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return directory, listen.FrameClient{Endpoint: endpoint, Server: &listen.ServerExpectation{Principal: principal, Program: program}, Timeout: 5 * time.Second, MaxFrame: 1 << 20}
}

func TestApplicationEngineWriteFenceRejectsEpochOrConnectionLoss(t *testing.T) {
	changed := make(chan struct{})
	eligible := true
	active := func() bool { return eligible }
	if err := applicationEngineWriteFence(t.Context(), changed, active); err != nil {
		t.Fatal(err)
	}
	eligible = false
	if err := applicationEngineWriteFence(t.Context(), changed, active); !errors.Is(err, identity.ErrNotProven) {
		t.Fatalf("a withdrawn declaration reached the write guard: %v", err)
	}
	eligible = true
	close(changed)
	if err := applicationEngineWriteFence(t.Context(), changed, active); !errors.Is(err, identity.ErrNotProven) {
		t.Fatalf("an obsolete epoch reached the write guard: %v", err)
	}
}

type fixtureApplicationJob struct{ release atomic.Int32 }

func (*fixtureApplicationJob) contains(identity.Process) error { return nil }
func (j *fixtureApplicationJob) Close() error {
	j.release.Add(1)
	return nil
}

func TestLocalApplicationHostWithdrawsOnEpochChangeAndDisconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	directory := chooserStateDirectory(t, t.TempDir())
	program := registration1459Program("comfyui-connector.exe")
	descriptor, file := registration1459File(t, "comfyui", program, "ComfyUI")
	file.Raw = registration.EncodeManifest(&registration.Manifest{
		Version: "applications@3", Name: descriptor.Name, Title: descriptor.Title,
		Host: registration.HostRecipe{ReadinessDeadlineMs: 1000}, Offers: appmodel.CommandDeclaration{Version: "appmodel@1"},
	})
	file.Digest = applicationV3Hash(file.Raw)
	if out := directory.publishApplicationV3(ctx, descriptor, file, "operator", ""); out.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("publish kept app: %+v", out)
	}
	revision := directory.v3.entries[descriptor.Name].Revision
	owner, changed, err := directory.keptEngineOwner(ctx, program)
	if err != nil || owner.name != "comfyui" || owner.revision != revision || owner.generation == "" || owner.epoch == "" {
		t.Fatalf("kept application owner: %+v %v", owner, err)
	}
	if _, _, err := directory.keptEngineOwner(ctx, registration1459Program("other.exe")); err == nil {
		t.Fatal("an unrelated program received the kept registration")
	}
	start := func() (*applicationLocalHost, chan struct{}, <-chan struct{}, *fixtureApplicationJob) {
		job := &fixtureApplicationJob{}
		connection := make(chan struct{})
		done := make(chan struct{})
		host := &applicationLocalHost{owner: owner, directory: directory, connection: connection, retired: make(chan struct{}), job: job}
		if old := directory.localEngineHosts.replace(host); old != nil {
			if err := old.close(); err != nil {
				t.Fatal(err)
			}
		}
		go func() {
			defer close(done)
			host.watch(ctx, changed, nil)
		}()
		return host, connection, done, job
	}
	wait := func(done <-chan struct{}) {
		t.Helper()
		select {
		case <-done:
		case <-ctx.Done():
			t.Fatal("the application engine report did not withdraw")
		}
	}
	host, connection, done, job := start()
	close(connection)
	wait(done)
	if host.current() || job.release.Load() != 1 {
		t.Fatalf("disconnect did not retire the host and release its job once: %d", job.release.Load())
	}
	_, previous, retired, first := start()
	replacement, _, replacementDone, second := start()
	close(previous)
	wait(retired)
	if !replacement.current() || first.release.Load() != 1 {
		t.Fatal("the old connection withdrew a replacement or retained its job")
	}

	caller := rights.Subject{Account: setupTestAccount, Program: "operator"}
	changedState := directory.changeApplicationV3(ctx, caller, "comfyui", revision, "disabled")
	if changedState.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("kept registration disable: %+v", changedState)
	}
	wait(replacementDone)
	if replacement.current() || second.release.Load() != 1 {
		t.Fatal("the disabled epoch retained its report or job")
	}
	if _, _, err := directory.keptEngineOwner(ctx, program); err == nil {
		t.Fatal("a disabled registration supplied local engine authority")
	}

	// Re-enable the app while a declaration prepared for the old kept
	// generation is still waiting to publish. Use the DeclareLocalHost commit
	// path, including its fresh directory read and store replacement.
	enabled := directory.changeApplicationV3(ctx, caller, "comfyui", changedState.Revision, "enabled")
	if enabled.Outcome != legacy.ApplicationOutcomeApplied {
		t.Fatalf("re-enable kept registration: %+v", enabled)
	}
	current, _, err := directory.keptEngineOwner(ctx, program)
	if err != nil || current == owner {
		t.Fatalf("current registration did not advance: %+v %v", current, err)
	}
	confirm := func() error { return nil }
	candidate := func(kept keptEngineApplication) *applicationLocalHost {
		return &applicationLocalHost{owner: kept, directory: directory, connection: make(chan struct{}),
			retired: make(chan struct{}), job: &fixtureApplicationJob{}}
	}
	live, stale := candidate(current), candidate(owner)
	defer stale.close()
	defer live.close()
	if err := directory.publishApplicationLocalHost(ctx, ctx, live, confirm); err != nil {
		t.Fatal(err)
	}
	if err := directory.publishApplicationLocalHost(ctx, ctx, stale, confirm); err == nil {
		t.Fatal("a declaration prepared in the obsolete kept generation published after its replacement")
	}
	if !live.current() || stale.current() || live.job.(*fixtureApplicationJob).release.Load() != 0 {
		t.Fatal("the stale publication displaced the current declaration or released its job")
	}
}

func TestDeclaredWireIsJudgedAfterTheCaller(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	directory, transport := startNativeLocalHostFixture(t, ctx, mustProviderEndpoint(t, "local-host-wire-order"), registration1459Program("other.exe"))
	session, err := transport.OpenSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := applications.NewApplicationsClient(localHostFixtureExchange(func(frame []byte) ([]byte, error) {
		return session.ExchangeFrameContext(ctx, frame)
	}))
	out, err := client.DeclareLocalHost(applications.LocalHostDeclaration{Base: "http://127.0.0.1:12345", Profiles: []string{"image"}, Wire: "ollama"})
	if err != nil || out.Outcome != applications.OutcomeForbidden || out.Reason == "host:wire" {
		t.Fatalf("a caller without a kept registration was answered on its wire: %+v %v", out, err)
	}
	if files := directory.localEngineHosts.files(); len(files) != 0 {
		t.Fatalf("a refused declaration entered the engine directory: %+v", files)
	}
}

// A ComfyUI that reports its own server builds no router host: the router
// leaves ComfyUI's pictures to the image provider ComfyUI registered.
func TestComfyUILocalHostLeavesPicturesToItsProvider(t *testing.T) {
	entry, err := localApplicationHostEntry("comfyui", "comfyui", "http://127.0.0.1:8188", []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	var hosts applicationLocalHosts
	host := &applicationLocalHost{owner: keptEngineApplication{name: "comfyui"}, file: newHostFile(entry, "comfyui"),
		connection: make(chan struct{}), retired: make(chan struct{})}
	hosts.replace(host)
	if !host.live() {
		t.Fatal("the fixture host is not live")
	}
	if files := hosts.files(); len(files) != 0 {
		t.Fatalf("ComfyUI's own server entered the router: %+v", files)
	}
	if _, err := router.NewLocal("comfyui", "http://127.0.0.1:8188"); err == nil {
		t.Fatal("the router still builds a ComfyUI host")
	}
}

// An app that declares its listener with an empty wire and has no host kind
// stays declared and readable, gets no route, and one log line says why.
func TestAnEmptyWireWithNoKindLogsAndStaysUnrouted(t *testing.T) {
	var logged bytes.Buffer
	saved := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(saved) })
	entry, err := localApplicationHostEntry("test-kindless-app", "test-kindless-app", "http://127.0.0.1:8190", []string{router.ProfileImage})
	if err != nil {
		t.Fatal(err)
	}
	var hosts applicationLocalHosts
	host := &applicationLocalHost{owner: keptEngineApplication{name: "test-kindless-app"}, file: newHostFile(entry, "test-kindless-app"),
		connection: make(chan struct{}), retired: make(chan struct{})}
	hosts.replace(host)
	if hosts.current("test-kindless-app") != host {
		t.Fatal("the declaration is not readable")
	}
	if files := hosts.files(); len(files) != 0 {
		t.Fatalf("a kindless declaration got a route: %+v", files)
	}
	if n := strings.Count(logged.String(), "application host builds no route"); n != 1 || !strings.Contains(logged.String(), "test-kindless-app") {
		t.Fatalf("log %q", logged.String())
	}
}
