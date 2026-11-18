//go:build windows

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/openabstractions/abstraction-facade/go-core/resolution"
	"github.com/openabstractions/abstraction-facade/go-core/resolverhost"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	acceptance "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

func TestGroupedKeepPublicationResumesFromCommittedStateAfterShutdown(t *testing.T) {
	if !statusTransportProvesProgram(t) {
		t.Fatal("combined Windows fixture requires native Program proof")
	}
	t.Run("caller cancellation", func(t *testing.T) {
		testGroupedKeepPublicationRestart(t, false)
	})
	t.Run("resolver only", func(t *testing.T) {
		testGroupedKeepPublicationRestart(t, true)
	})
}

func testGroupedKeepPublicationRestart(t *testing.T, resolverOnly bool) {
	t.Helper()
	ctx, cancel := runtimeTestContext(t, t.Context())
	defer cancel()
	options, _ := isolatedRuntime(t)
	writeStateFile(t, filepath.Join(options.stateDir, "inference", inferenceHostsFile), `{"local":[],"declared":false}`)
	interrupted := errors.New("fixture: outgoing observer wake interrupted by shutdown")
	report := func(err error) {
		if !errors.Is(err, interrupted) {
			t.Errorf("unexpected runtime report: %v", err)
		}
	}
	rights, err := composeRights(options)
	closeRightsAtCleanup(t, rights)
	if err != nil {
		t.Fatal(err)
	}
	credentials, err := composeCredentials(options, rights, report)
	if err != nil {
		t.Fatal(err)
	}
	closeCredentials := sync.OnceFunc(credentials.close)
	t.Cleanup(closeCredentials)
	inferred, err := composeInference(t.Context(), options, credentials, nil, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(inferred.close)
	p, mediation, group := inferred.providers, inferred.mediation, inferred.programReview
	if p == nil || mediation == nil || group == nil || inferred.registry == nil {
		t.Fatal("fixture did not compose the native provider owners")
	}
	run := newSelfRegisteredRunWith(t, true)
	// Both runtimes must open the same on-disk registration index.
	run.state = options.stateDir
	run.start(t)
	run.d.askKeep = nil
	const name = "grouped-publication-restart"
	candidate := publishShutdownReviewFixture(t, run, name)
	p.readyRegistrationDirectory.Store(run.d)
	// Complete startup adoption before installing the test's gate around the
	// checked wake, so the gate encloses the same publisher used in production.
	if err := p.adoptAtStartup(ctx); err != nil {
		t.Fatal(err)
	}
	group.snapshot(run.ctx, []shippedImageReviewCandidate{candidate})
	group.attach(run.k)
	t.Cleanup(group.stop)
	group.mu.Lock()
	question := group.question
	group.mu.Unlock()
	if question == "" {
		t.Fatal("fixture did not admit its native grouped question")
	}
	appsEndpoint := shortMediationEndpoint(t)
	apps, err := listenApplications(appsEndpoint, run.d, run.f.answerer.Account, report)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := apps.Close(); err != nil {
			t.Error(err)
		}
	})
	configStore, configKey := isolatedConfigStore(options.stateDir)
	hostOptions := facaderuntime.Options{
		Endpoint: options.endpoint, ConfigEndpoint: options.configEndpoint, LogEndpoint: options.logEndpoint,
		ConfigStore: configStore, ConfigUserKey: configKey, ConfigWithoutMachine: true, Sink: chat3CompositionSink{},
		OnError: report,
	}
	routerEndpoint, err := runtimeRouterEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	resourceEndpoint, err := resourceTableEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	inferred.configure(&hostOptions, routerEndpoint, resourceEndpoint)
	configureApplications(&hostOptions, apps, appsEndpoint)
	run.f.a.endpoint = shortMediationEndpoint(t)
	run.f.a.configure(&hostOptions)
	rights.configure(&hostOptions, acceptance.ResourceActions)
	if err := rights.install(hostOptions.RightsActions, installationRules(hostOptions, nil)); err != nil {
		t.Fatal(err)
	}
	host, err := facaderuntime.Listen(hostOptions)
	if err != nil {
		t.Fatal(err)
	}
	// The resolver-only case keeps the caller live independently of the test watchdog.
	hostCtx, stopHost := context.WithCancel(context.Background())
	defer stopHost()
	serveDone := make(chan error, 1)
	go func() { serveDone <- host.Serve(hostCtx); close(serveDone) }()
	t.Cleanup(func() {
		stopHost()
		if err := host.Close(); err != nil {
			t.Error(err)
		}
		if err := <-serveDone; err != nil {
			t.Error(err)
		}
	})
	eventuallyInTest(t, "providers and mediation starting", func() bool {
		p.mu.Lock()
		serving := p.serving
		p.mu.Unlock()
		mediation.mu.Lock()
		started := mediation.ctx != nil
		mediation.mu.Unlock()
		return serving && started
	})
	projectionEntered, releaseProjection := make(chan struct{}), make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseProjection) }) }
	defer release()
	var commits, projectionAttempts atomic.Int32
	if !run.d.lock(ctx) {
		t.Fatal("fixture registry lock unavailable", ctx.Err())
	}
	if run.d.wakeProgramObservers == nil {
		run.d.unlock()
		t.Fatal("adoption did not connect the checked provider wake")
	}
	run.d.v3.written = func() { commits.Add(1) }
	run.d.wakeProgramObservers = func() error {
		projectionAttempts.Add(1)
		enterOnce.Do(func() { close(projectionEntered) })
		<-releaseProjection
		// The admitted wake has reached its real publication boundary, but
		// the outgoing projector loses its lifetime before it can publish.
		if group.ctx.Err() == nil {
			t.Error("the fixture interrupted a live projector")
		}
		return interrupted
	}
	run.d.unlock()
	answer(t, run.f, question, "keep")
	awaitPublicationTest(t, ctx, projectionEntered, "durable Keep reaching the checked projector")
	reading, found := run.d.programReviewReading(ctx, candidate.Key)
	if !found || commits.Load() != 1 || reading.record.State != registration.StateEnabled ||
		reading.approval.OwnKeep != (ownRegistrationKeep{
			Question: question, RequestedRevision: candidate.Revision, CommittedRevision: reading.record.Revision,
		}) {
		t.Fatal("expected exactly one durable Keep before publication", reading.record, reading.approval, commits.Load())
	}
	projected := func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.supervisors[name] != nil
	}
	if projected() {
		t.Fatal("the provider was projected before the gated wake")
	}
	if resolverOnly {
		closePublicationFixtureResolver(t, ctx, host, options.endpoint, options.logEndpoint)
	} else {
		stopHost()
	}
	awaitPublicationTest(t, ctx, group.ctx.Done(), "provider Close sealing grouped review")
	if resolverOnly && hostCtx.Err() != nil {
		t.Fatal("the caller was cancelled during resolver-only shutdown", hostCtx.Err())
	}
	mediation.mu.Lock()
	mediationClosed := mediation.closed
	mediation.mu.Unlock()
	if apps.ctx.Err() != nil || inferred.registry.ctx.Err() != nil || mediationClosed {
		t.Fatal("the runtime closed a dependent service while the outgoing answer worker still owned its wake")
	}
	release()
	if err := awaitPublicationTest(t, ctx, serveDone, "Host.Serve joining its workers"); err != nil {
		t.Fatal(err)
	}
	if err := host.Close(); err != nil {
		t.Fatal("outgoing Close", err)
	}
	if projected() || commits.Load() != 1 || projectionAttempts.Load() != 1 ||
		apps.ctx.Err() == nil || inferred.registry.ctx.Err() == nil {
		t.Fatal("shutdown retried the undelivered wake, changed the Keep, or left services open", commits.Load(), projectionAttempts.Load())
	}

	// This directly composed listener was not passed to the outgoing Host.
	closeCredentials()
	run.cancel()
	checkGroupedKeepOnRuntimeRestart(t, ctx, options, name, reading)
	run.start(t)
	reopened, found := run.d.programReviewReading(ctx, candidate.Key)
	if !found || reopened.record.Revision != reading.record.Revision || reopened.record.Epoch != reading.record.Epoch ||
		reopened.source != reading.source || reopened.approval.OwnKeep != reading.approval.OwnKeep {
		t.Fatalf("restart did not preserve the exact stored Keep: %+v", reopened)
	}
}

func checkGroupedKeepOnRuntimeRestart(t *testing.T, ctx context.Context, options runtimeFlags, name string, kept programReviewReading) {
	t.Helper()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	ready, stopped := make(chan struct{}), make(chan error, 1)
	go func() {
		stopped <- runRuntimeReady(runCtx, options, func() error { close(ready); return nil })
		close(stopped)
	}()
	t.Cleanup(func() {
		stop()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	})
	select {
	case <-ready:
	case err := <-stopped:
		t.Fatal("restarted runtime did not become ready", err)
	case <-ctx.Done():
		t.Fatal("restarted runtime did not become ready", ctx.Err())
	}
	server, err := mediationServerExpectation()
	if err != nil {
		t.Fatal(err)
	}
	endpoint, err := registryEndpoint(options)
	if err != nil {
		t.Fatal(err)
	}
	transport := (listen.FrameClient{Endpoint: endpoint, Server: &server, MaxFrame: 1 << 20}).WithContext(ctx)
	page, err := registration.NewRegistryV3Client(transport).Observe("", 0)
	if err != nil || page.Outcome != registration.OutcomePage {
		t.Fatalf("fresh native observer could not read the committed registration: %+v %v", page, err)
	}
	i := slices.IndexFunc(page.Registrations, func(row registration.Registration) bool { return row.Key == kept.record.Key })
	if i < 0 {
		t.Fatal("fresh native observer omitted the kept registration")
	}
	row := page.Registrations[i]
	if row.Revision != kept.record.Revision || row.Epoch != kept.record.Epoch || row.State != registration.StateEnabled ||
		row.Verification != kept.record.Verification {
		t.Fatalf("fresh native observer published a different registration: %+v", row)
	}
	projected, err := wire.NewRegistryClient(transport).Declarations()
	if err != nil || projected.Outcome != wire.DeclarationListOutcomePage {
		t.Fatalf("fresh native observer could not read the startup projection: %+v %v", projected, err)
	}
	i = slices.IndexFunc(projected.Declarations, func(state wire.DeclarationState) bool { return state.Declaration.Name == name })
	if i < 0 {
		t.Fatal("startup did not project the kept provider")
	}
	state := projected.Declarations[i]
	if state.Readiness != wire.DeclarationReadinessIdle || state.Declaration.Program != row.Spec.Program {
		t.Fatalf("startup did not project the committed on-demand provider: %+v", state)
	}
	stop()
	if err := awaitPublicationTest(t, ctx, stopped, "restarted runtime to stop"); err != nil {
		t.Fatal(err)
	}
}

// The ruling permits this test to read the resolver set by Listen. The test
// never changes the field or reaches into the resolver's own state.
func publicationFixtureResolver(t *testing.T, host *facaderuntime.Host) *resolverhost.Host {
	t.Helper()
	if host == nil {
		t.Fatal("fixture Host is missing")
	}
	field := reflect.ValueOf(host).Elem().FieldByName("resolver")
	if !field.IsValid() || field.Type() != reflect.TypeFor[*resolverhost.Host]() || !field.CanAddr() || field.IsNil() {
		t.Fatal("fixture Host has no readable resolver of the ruled type")
	}
	return *(**resolverhost.Host)(unsafe.Pointer(field.UnsafeAddr()))
}

func closePublicationFixtureResolver(t *testing.T, ctx context.Context, host *facaderuntime.Host, endpoint, logEndpoint string) {
	t.Helper()
	resolver := publicationFixtureResolver(t, host)
	server, err := mediationServerExpectation()
	if err != nil {
		t.Fatal(err)
	}
	// No sessions means each request opens a fresh pipe connection, including
	// the request after Close. The first one proves the exact serving process.
	client := wire.NewResolverClient(listen.FrameClient{Endpoint: endpoint, Server: &server,
		MaxFrame: 1 << 20}.WithContext(ctx))
	request := wire.ResolveRequest{Capability: "abstraction.logging", Contracts: []string{"abstraction.logging/sink@1"}, Scope: wire.ScopeLocal}
	result, err := client.Resolve(request)
	if err != nil || resolution.ValidateResult(request, result) != nil || result.Status != wire.ResolutionStatusResolved ||
		result.Reference == nil || result.Reference.Endpoint != logEndpoint {
		t.Fatalf("verified resolver did not return the exact fixture log service: %+v %v", result, err)
	}
	if err := resolver.Close(); err != nil {
		t.Fatal("closing only the fixture resolver", err)
	}
	result, err = client.Resolve(request)
	var openErr *fs.PathError
	if !errors.As(err, &openErr) || openErr.Op != "open" || openErr.Path != endpoint || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("fresh request did not fail to connect to the closed resolver: %+v %v", result, err)
	}
}

func publishShutdownReviewFixture(t *testing.T, run *selfRegisteredRun, name string) shippedImageReviewCandidate {
	t.Helper()
	self := testProgram(t)
	file, err := os.CreateTemp(filepath.Dir(self), "grouped-shutdown-*.exe")
	if err != nil {
		t.Fatal(err)
	}
	path := file.Name()
	t.Cleanup(func() { os.Remove(path) })
	_, err = file.Write([]byte("inert grouped shutdown fixture"))
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	key := identity.NormalizeSubjectProgram(path)
	image, err := openRegistryProgramImage(run.ctx, fileid.Self, key)
	if err != nil {
		t.Fatal(err)
	}
	prior := &applicationV3Source{Program: key, FileKey: applicationV3HeldKey(image), Code: image.Code, Proof: image.Proof}
	if err := image.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("new inert image the fixture person may keep"), 0600); err != nil {
		t.Fatal(err)
	}
	candidate := registry3Candidate(t, name)
	candidate.Key, candidate.Spec.Program = key, key
	candidate.Source = registration.SourceInstallation
	candidate.Verification, candidate.VerificationReason = registration.VerificationChanged, "identity:changed"
	change := run.d.publishProgramRegistration(run.ctx, "", true, candidate, prior, "fixture-native-owner")
	if change.Outcome != registration.OutcomeApplied {
		t.Fatal(change)
	}
	return shippedImageReviewCandidate{key, change.Revision, "approval:pending"}
}
