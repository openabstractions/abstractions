package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/resolution"
	facaderuntime "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	inferenceservice "github.com/openabstractions/abstraction-inference/go/service"
	logstore "github.com/openabstractions/abstraction-logging/go/service/store"
	router "github.com/openabstractions/abstraction-router/go"
)

const readinessFixtureGuarantee = "abstraction.inference/mediation-fixture@1"
const mediationCloseQuiet = 25 * time.Millisecond

type readinessTestWait struct {
	route string
	delay time.Duration
	tick  chan struct{}
}

func readinessTestClock() (chan readinessTestWait, func(context.Context, string, time.Duration) bool) {
	waits := make(chan readinessTestWait, 16)
	return waits, func(ctx context.Context, route string, delay time.Duration) bool {
		tick := make(chan struct{})
		select {
		case waits <- readinessTestWait{route, delay, tick}:
		case <-ctx.Done():
			return false
		}
		select {
		case <-tick:
			return true
		case <-ctx.Done():
			return false
		}
	}
}

type mediationReadinessFixture struct {
	providers *runtimeProviders
	mediation *providerMediation
	resolver  *resolution.Client
	changed   <-chan struct{}
}

func readinessTestProvider(t *testing.T, name string) providerFile {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return providerFile{Version: providerFileVersion, Generation: "readiness-fixture", Source: declarationSourceProduct,
		Declaration: providerDeclaration{Name: name, Program: program, Endpoint: name + "-endpoint",
			Transport: transportNative, Contracts: []string{inference.Contract}, Activation: wire.ActivationOnDemand.String(),
			Arguments: []string{providerEndpointToken}, Models: []string{"owner/readiness-fixture"}, Guarantees: []string{readinessFixtureGuarantee}}}
}

func newMediationReadinessFixture(t *testing.T, files []providerFile, paired *router.Host, builtin bool, report func(error)) mediationReadinessFixture {
	t.Helper()
	if !statusTransportProvesProgram(t) || runtime.GOOS == "darwin" {
		t.Skip("mediated Program proof unavailable")
	}
	providers, err := openFixtureProviders(t, t.TempDir(), false, func(err error) { t.Error(err) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := providers.Close(); err != nil {
			t.Error(err)
		}
	})
	providers.adopted = true
	projectProviderFiles(t, providers, files)
	if paired != nil {
		providers.setPairedHosts(func() ([]*router.Host, error) { return []*router.Host{paired}, nil })
	}
	provider, err := inference.New(inference.Config{Router: router.New(),
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "forbidden", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "not_permitted"
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := provider.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, file := range files {
		if file.Declaration.Activation != wire.ActivationAttach.String() {
			continue
		}
		supervisor := providers.lookup(file.Declaration.Name)
		if supervisor == nil || supervisor.endpointErr != nil {
			t.Fatalf("attached fixture did not have a usable declaration: %v", supervisor)
		}
		attached, err := inferenceservice.Listen(supervisor.endpoint, provider)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- attached.Serve(ctx) }()
		t.Cleanup(func() {
			cancel()
			if err := attached.Close(); err != nil {
				t.Error(err)
			}
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		readiness, reason := supervisor.probe()
		if readiness != wire.DeclarationReadinessReady {
			t.Fatalf("attached fixture did not answer its real readiness probe: %v %s", readiness, reason)
		}
		supervisor.set(readiness, reason)
	}
	mediation, err := newProviderMediation(shortMediationEndpoint(t), provider, providers, report, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	options, _ := isolatedRuntime(t)
	configStore, configKey := isolatedConfigStore(options.stateDir)
	facadeOptions := facaderuntime.Options{Endpoint: options.endpoint, ConfigEndpoint: options.configEndpoint, LogEndpoint: options.logEndpoint,
		ConfigStore: configStore, ConfigUserKey: configKey, ConfigWithoutMachine: true, Sink: chat3CompositionSink{}, Providers: providers}
	if builtin {
		facadeOptions.InferenceEndpoint = shortMediationEndpoint(t)
		facadeOptions.Inference, err = inferenceservice.Listen(facadeOptions.InferenceEndpoint, provider)
		if err != nil {
			t.Fatal(err)
		}
	}
	host, err := facaderuntime.Listen(facadeOptions)
	if err != nil {
		_ = mediation.Close()
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := host.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	t.Cleanup(func() {
		if err := mediation.Close(); err != nil {
			t.Error(err)
		}
	})
	server, err := mediationServerExpectation()
	if err != nil {
		t.Fatal(err)
	}
	changed := make(chan struct{}, 1)
	providers.Watch(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	return mediationReadinessFixture{providers, mediation, resolution.NewVerifiedClient(options.endpoint, 0, server), changed}
}

func (f mediationReadinessFixture) resolve(t *testing.T, ctx context.Context, guarantee, machine string) wire.ResolveResult {
	t.Helper()
	request := wire.ResolveRequest{Capability: "abstraction.inference", Contracts: []string{inference.Contract}, Scope: wire.ScopeLocal}
	if guarantee != "" {
		request.Guarantees = []string{guarantee}
	}
	var result wire.ResolveResult
	var err error
	if machine == "" {
		result, err = f.resolver.Resolve(ctx, request)
	} else {
		request.Scope = wire.ScopeRemote
		result, err = f.resolver.ResolveOnMachine(ctx, request, machine)
	}
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (f mediationReadinessFixture) awaitResolution(t *testing.T, ctx context.Context, guarantee, machine, endpoint string) {
	t.Helper()
	for {
		result := f.resolve(t, ctx, guarantee, machine)
		if result.Status == wire.ResolutionStatusResolved && result.Reference != nil && result.Reference.Endpoint == endpoint {
			return
		}
		awaitPublicationTest(t, ctx, f.changed, "exact mediation endpoint reaching the resolver")
	}
}

type mediationReadinessLog struct {
	chat3CompositionSink
	records chan logstore.Record
}

func (l mediationReadinessLog) AdmitAttributed(record logstore.Record, _ logstore.Emitter) error {
	if strings.HasPrefix(record.Msg, "provider mediation:") {
		l.records <- record
	}
	return nil
}

func TestMediationReadinessRetriesUntilTheRealRouteDescribes(t *testing.T) {
	for _, kind := range []string{"on-demand", "attached", "paired"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			const name = "mediation-readiness"
			file := readinessTestProvider(t, name)
			if kind == "attached" {
				file.Declaration.Activation = wire.ActivationAttach.String()
			}
			files, bindingID, machine := []providerFile{file}, file.bindingID(), ""
			var pair *router.Host
			if kind == "paired" {
				files, bindingID, machine = nil, "paired:fixture-readiness", name
				pair = &router.Host{Name: machine, BindingID: bindingID, Wire: router.WireRemote}
			}
			log := mediationReadinessLog{records: make(chan logstore.Record, 24)}
			stopLog, err := useRuntimeDiagnostics(log)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(stopLog)
			f := newMediationReadinessFixture(t, files, pair, true, runtimeReporter(io.Discard))
			endpoint := mediatedProviderEndpoint(f.mediation.base, bindingID)
			waits, wait := readinessTestClock()
			var attempts atomic.Int32
			firstAttempt, releaseFirst := make(chan struct{}), make(chan struct{})
			var openFirst sync.Once
			unblock := func() { openFirst.Do(func() { close(releaseFirst) }) }
			defer unblock()
			f.mediation.readiness = mediationReadinessHooks{wait: wait, beforeDescribe: func(call context.Context, _ string) error {
				switch attempt := attempts.Add(1); {
				case attempt == 1:
					close(firstAttempt)
					select {
					case <-releaseFirst:
					case <-call.Done():
						return call.Err()
					}
					return errors.New("fixture endpoint temporarily unavailable")
				case attempt == 2:
					return errors.New("fixture endpoint temporarily unavailable")
				case attempt <= 9:
					return errors.New("fixture endpoint still opening")
				default:
					return nil
				}
			}}
			if err := f.mediation.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			awaitPublicationTest(t, ctx, firstAttempt, "first production Describe attempt")
			for range 12 {
				f.providers.notify("test event provider_mediation_readiness_test 4")
			}
			if result := f.resolve(t, ctx, "", ""); result.Reference == nil || result.Reference.Provider != "openabstractions.user-runtime" {
				t.Fatalf("ordinary inference lost its runtime fallback: %+v", result)
			}
			if result := f.resolve(t, ctx, readinessFixtureGuaranteeFor(machine), machine); result.Status != wire.ResolutionStatusNotReady || result.Reference != nil {
				t.Fatalf("required route offered before the first Describe: %+v", result)
			}
			unblock()
			delays := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second,
				4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
			for i, delay := range delays {
				step := awaitPublicationTest(t, ctx, waits, "Describe retry wait")
				if step.route != endpoint || step.delay != delay || attempts.Load() != int32(i+1) {
					t.Fatalf("wait %d has %s, %v, %d attempts", i, step.route, step.delay, attempts.Load())
				}
				if i == 0 {
					for range 12 {
						f.providers.notify("test event provider_mediation_readiness_test 5")
					}
				}
				if result := f.resolve(t, ctx, readinessFixtureGuaranteeFor(machine), machine); result.Status != wire.ResolutionStatusNotReady || result.Reference != nil {
					t.Fatalf("required route offered during wait %d: %+v", i, result)
				}
				close(step.tick)
			}
			f.awaitResolution(t, ctx, readinessFixtureGuaranteeFor(machine), machine, endpoint)
			if attempts.Load() != 10 {
				t.Fatalf("Describe ran %d times", attempts.Load())
			}
			if kind == "on-demand" && activated(f.providers.lookup(name)) {
				t.Fatal("readiness activated the on-demand program")
			}
			if kind == "attached" {
				supervisor := f.providers.lookup(name)
				supervisor.mu.Lock()
				launched := supervisor.child != nil || supervisor.restarts != 0
				supervisor.mu.Unlock()
				if launched {
					t.Fatal("readiness launched the attached program")
				}
			}
			for i, suffix := range []string{"fixture endpoint temporarily unavailable", "fixture endpoint still opening", "recovered"} {
				record := awaitPublicationTest(t, ctx, log.records, "readiness diagnostic")
				level := logstore.LevelWarn
				if i == 2 {
					level = logstore.LevelInfo
				}
				if record.Level != level || record.Msg != "provider mediation: describe "+endpoint+": "+suffix {
					t.Fatalf("diagnostic %d: %+v", i, record)
				}
			}
			select {
			case record := <-log.records:
				t.Fatalf("unexpected repeat readiness diagnostic: %+v", record)
			default:
			}
		})
	}
}

func readinessFixtureGuaranteeFor(machine string) string {
	if machine != "" {
		return ""
	}
	return readinessFixtureGuarantee
}

func TestMediationReadinessRetriesEveryProofReadAgainstCurrentRoutes(t *testing.T) {
	for _, part := range []mediationProofPart{mediationProofAccount, mediationProofProcess, mediationProofProgram} {
		t.Run(string(part), func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			first := readinessTestProvider(t, "mediation-proof")
			f := newMediationReadinessFixture(t, []providerFile{first}, nil, false, nil)
			waits, wait := readinessTestClock()
			var reads atomic.Int32
			f.mediation.readiness = mediationReadinessHooks{wait: wait, beforeProofRead: func(read mediationProofPart) error {
				if read == part && reads.Add(1) <= 3 {
					return errors.New("fixture proof read unavailable")
				}
				return nil
			}}
			if err := f.mediation.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if reads.Load() != 1 {
				t.Fatal("Start did not make its first proof attempt synchronously")
			}
			current := first
			current.Generation = "replacement"
			for n, delay := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second} {
				step := awaitPublicationTest(t, ctx, waits, "process proof retry wait")
				if step.route != "" || step.delay != delay || reads.Load() != int32(n+1) {
					t.Fatalf("proof wait %d: %+v with %d reads", n, step, reads.Load())
				}
				if result := f.resolve(t, ctx, readinessFixtureGuarantee, ""); result.Status != wire.ResolutionStatusNotReady || result.Reference != nil {
					t.Fatalf("route offered without complete process proof: %+v", result)
				}
				if n == 0 {
					projectProviderFiles(t, f.providers, []providerFile{current})
				}
				close(step.tick)
			}
			endpoint := mediatedProviderEndpoint(f.mediation.base, current.bindingID())
			f.awaitResolution(t, ctx, readinessFixtureGuarantee, "", endpoint)
			if _, present := f.providers.mediatedEndpoint(first.bindingID()); present {
				t.Fatal("proof recovery republished a replaced generation")
			}
			if reads.Load() != 4 {
				t.Fatalf("process proof read %d times", reads.Load())
			}
		})
	}
}

func TestMediationReadinessCloseJoinsACountedWorkerForBothCallers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := &providerMediation{providers: &runtimeProviders{}}
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		defer release()
		m.workers.Add(1)
		go func() {
			defer m.workers.Done()
			<-held
		}()

		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- m.Close() }()
		synctest.Wait()
		m.mu.Lock()
		closed := m.closed
		m.mu.Unlock()
		if !closed {
			t.Fatal("first Close did not set the shutdown fence")
		}

		go func() { second <- m.Close() }()
		synctest.Wait()
		select {
		case err := <-first:
			t.Fatalf("first Close returned before the held worker: %v", err)
		case err := <-second:
			t.Fatalf("second Close returned before the held worker: %v", err)
		default:
		}

		release()
		firstErr, secondErr := <-first, <-second
		if firstErr != nil || secondErr != firstErr {
			t.Fatalf("Close results after joining the worker: %v and %v", firstErr, secondErr)
		}
	})
}

func TestMediationReadinessCloseJoinsTheInitialProofForBothCallers(t *testing.T) {
	for _, part := range []mediationProofPart{mediationProofAccount, mediationProofProcess, mediationProofProgram} {
		t.Run(string(part), func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			file := readinessTestProvider(t, "mediation-proof-close")
			f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			f.mediation.readiness.beforeProofRead = func(read mediationProofPart) error {
				if read == part {
					close(entered)
					<-release
				}
				return nil
			}
			started := make(chan error, 1)
			go func() { started <- f.mediation.Start(t.Context()) }()
			awaitPublicationTest(t, ctx, entered, "held initial process proof read")
			if err := f.mediation.Start(t.Context()); err == nil {
				t.Fatal("second Start did not refuse the in-progress first proof")
			}
			assertMediationCloseJoins(t, ctx, f.mediation, unblock)
			if err := awaitPublicationTest(t, ctx, started, "Start returning after proof is released"); err != nil {
				t.Fatal(err)
			}
			if _, present := f.providers.mediatedEndpoint(file.bindingID()); present {
				t.Fatal("shutdown installed the late process proof")
			}
		})
	}
}

func TestMediationReadinessDiscardsLateRealDescribe(t *testing.T) {
	for _, change := range []string{"withdrawn", "replaced", "stopped and reopened", "closed"} {
		t.Run(change, func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			file := readinessTestProvider(t, "mediation-late-describe")
			f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			var replies atomic.Int32
			f.mediation.readiness.afterDescribe = func(context.Context, string) {
				if replies.Add(1) == 1 {
					close(entered)
					<-release
				}
			}
			if err := f.mediation.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			awaitPublicationTest(t, ctx, entered, "real process-bound Describe reply held before publication")
			f.mediation.mu.Lock()
			old := f.mediation.routes[file.bindingID()]
			checking := old != nil && old.checking
			f.mediation.mu.Unlock()
			if !checking {
				t.Fatal("the real check did not reach its current mediation route")
			}
			current := file
			switch change {
			case "withdrawn":
				projectProviderFiles(t, f.providers, nil)
			case "replaced":
				current.Generation = "replacement"
				projectProviderFiles(t, f.providers, []providerFile{current})
			case "stopped and reopened":
				if err := old.host.Close(); err != nil {
					t.Fatal(err)
				}
				eventually(t, time.Second, "old mediation route stopping", func() bool {
					f.mediation.mu.Lock()
					defer f.mediation.mu.Unlock()
					return old.stopped
				})
				f.providers.notify("test event provider_mediation_readiness_test 6")
			case "closed":
				assertMediationCloseJoins(t, ctx, f.mediation, unblock)
			}
			unblock()
			eventually(t, time.Second, "old readiness check releasing its worker", func() bool {
				f.mediation.mu.Lock()
				defer f.mediation.mu.Unlock()
				return !old.checking
			})
			f.mediation.mu.Lock()
			oldReady, route := old.ready, f.mediation.routes[current.bindingID()]
			f.mediation.mu.Unlock()
			if oldReady || route == old {
				t.Fatal("late authenticated Describe revived its removed route")
			}
			if change == "replaced" || change == "stopped and reopened" {
				endpoint := mediatedProviderEndpoint(f.mediation.base, current.bindingID())
				f.awaitResolution(t, ctx, readinessFixtureGuarantee, "", endpoint)
			} else if result := f.resolve(t, ctx, readinessFixtureGuarantee, ""); result.Reference != nil {
				t.Fatalf("old route was offered after %s: %+v", change, result)
			}
		})
	}
}

// A stopped route keeps its endpoint name until its calls drain. A reconcile
// in that window keeps the route unready, and the drained Serve reopens it.
func TestMediationStoppedRouteReopensAfterItsCallsDrain(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	file := readinessTestProvider(t, "mediation-reopen-after-drain")
	f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
	served, drain := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(drain) }) }
	defer release()
	var calls atomic.Int32
	f.mediation.readiness.afterServe = func(string) {
		if calls.Add(1) == 1 {
			close(served)
			<-drain
		}
	}
	if err := f.mediation.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	endpoint := mediatedProviderEndpoint(f.mediation.base, file.bindingID())
	f.awaitResolution(t, ctx, readinessFixtureGuarantee, "", endpoint)
	f.mediation.mu.Lock()
	old := f.mediation.routes[file.bindingID()]
	f.mediation.mu.Unlock()
	if err := old.host.Close(); err != nil {
		t.Fatal(err)
	}
	awaitPublicationTest(t, ctx, served, "old route's Serve returning")
	// The held listener stands for the old host's undrained pipe instance.
	// The name is free once the clients of the old host have hung up.
	var held listen.Listener
	eventuallyInTest(t, "the old route's name getting free", func() bool {
		listener, err := listen.ListenFramed(endpoint, listen.Program)
		if err != nil {
			t.Log(err)
			return false
		}
		held = listener
		return true
	})
	f.providers.notify("test event provider_mediation_readiness_test reopen")
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	release()
	f.awaitResolution(t, ctx, readinessFixtureGuarantee, "", endpoint)
	f.mediation.mu.Lock()
	route := f.mediation.routes[file.bindingID()]
	f.mediation.mu.Unlock()
	if route == old {
		t.Fatal("the stopped route was offered again")
	}
}

func TestMediationReadinessCannotOfferAWithdrawalBeforeMediationSync(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	file := readinessTestProvider(t, "mediation-withdrawal")
	f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
	replyHeld, releaseReply := make(chan struct{}), make(chan struct{})
	syncHeld, releaseSync := make(chan struct{}), make(chan struct{})
	var replyOnce, syncOnce sync.Once
	resumeReply := func() { replyOnce.Do(func() { close(releaseReply) }) }
	resumeSync := func() { syncOnce.Do(func() { close(releaseSync) }) }
	defer resumeReply()
	defer resumeSync()
	f.mediation.readiness.afterDescribe = func(context.Context, string) { close(replyHeld); <-releaseReply }
	if err := f.mediation.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	awaitPublicationTest(t, ctx, replyHeld, "valid Describe awaiting publication")
	var armed atomic.Bool
	armed.Store(true)
	f.providers.setPairedHosts(func() ([]*router.Host, error) {
		if armed.CompareAndSwap(true, false) {
			close(syncHeld)
			<-releaseSync
		}
		return nil, nil
	})
	withdrawn := make(chan error, 1)
	go func() {
		// Use the same isolated product projection as the synchronous fixture.
		f.providers.productsMu.Lock()
		f.providers.product, f.providers.productHas = nil, true
		f.providers.productsMu.Unlock()
		withdrawn <- f.providers.refreshProgramRegistrationsChecked()
	}()
	awaitPublicationTest(t, ctx, syncHeld, "provider withdrawal holding its mediation read")
	if f.providers.lookup(file.Declaration.Name) != nil {
		t.Fatal("the provider was still current while its withdrawal reconciliation was held")
	}
	published := make(chan struct{}, 1)
	f.providers.Watch(func() {
		if candidate, found := f.providers.mediatedEndpoint(file.bindingID()); found && candidate.Ready {
			select {
			case published <- struct{}{}:
			default:
			}
		}
	})
	resumeReply()
	awaitPublicationTest(t, ctx, published, "real Describe completing while mediation reconciliation is held")
	if result := f.resolve(t, ctx, readinessFixtureGuarantee, ""); result.Reference != nil {
		t.Fatalf("current provider view offered an already withdrawn binding: %+v", result)
	}
	resumeSync()
	if err := awaitPublicationTest(t, ctx, withdrawn, "withdrawal reconciliation completing"); err != nil {
		t.Fatal(err)
	}
	if _, found := f.providers.mediatedEndpoint(file.bindingID()); found {
		t.Fatal("withdrawal reconciliation kept the old mediation generation")
	}
}

func TestMediationReadinessCancellationStopsBothRetryWaits(t *testing.T) {
	for _, proof := range []bool{false, true} {
		t.Run(fmt.Sprintf("proof=%t", proof), func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			file := readinessTestProvider(t, "mediation-wait-cancel")
			f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
			waits, wait := readinessTestClock()
			var attempts atomic.Int32
			fail := func() error {
				attempts.Add(1)
				return errors.New("fixture endpoint temporarily unavailable")
			}
			f.mediation.readiness.wait = wait
			if proof {
				f.mediation.readiness.beforeProofRead = func(mediationProofPart) error { return fail() }
			} else {
				f.mediation.readiness.beforeDescribe = func(context.Context, string) error { return fail() }
			}
			serving, stop := context.WithCancel(t.Context())
			defer stop()
			if err := f.mediation.Start(serving); err != nil {
				t.Fatal(err)
			}
			awaitPublicationTest(t, ctx, waits, "first readiness retry wait")
			stop()
			joined := make(chan struct{})
			go func() {
				f.mediation.workers.Wait()
				close(joined)
			}()
			awaitPublicationTest(t, ctx, joined, "cancelled service context ending readiness waits")
			if attempts.Load() != 1 {
				t.Fatalf("cancelled readiness attempted %d calls", attempts.Load())
			}
		})
	}
}

func TestMediationReadinessCloseJoinsCandidateNotification(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	file := readinessTestProvider(t, "mediation-close-notification")
	f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var began, released sync.Once
	unblock := func() { released.Do(func() { close(release) }) }
	defer unblock()
	f.providers.Watch(func() {
		if candidate, found := f.providers.mediatedEndpoint(file.bindingID()); found && candidate.Ready {
			began.Do(func() {
				close(entered)
				<-release
			})
		}
	})
	if err := f.mediation.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	awaitPublicationTest(t, ctx, entered, "published readiness notification entering")
	endpoint := mediatedProviderEndpoint(f.mediation.base, file.bindingID())
	f.awaitResolution(t, ctx, readinessFixtureGuarantee, "", endpoint)
	assertMediationCloseJoins(t, ctx, f.mediation, unblock)
	if result := f.resolve(t, ctx, readinessFixtureGuarantee, ""); result.Reference != nil {
		t.Fatalf("live resolver retained the closed mediation route: %+v", result)
	}
}

func TestMediationReadinessCloseJoinsReconciliationReadAndReport(t *testing.T) {
	if !statusTransportProvesProgram(t) || runtime.GOOS == "darwin" {
		t.Skip("mediated Program proof unavailable")
	}
	for _, stage := range []string{"paired read", "watcher report"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := testWaitContext(t, t.Context())
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			defer unblock()
			providers, err := openFixtureProviders(t, t.TempDir(), false, func(err error) { t.Error(err) })
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := providers.Close(); err != nil {
					t.Error(err)
				}
			})
			var diagnostics atomic.Int32
			m, err := newProviderMediation(shortMediationEndpoint(t), &inference.Provider{}, providers, func(err error) {
				if stage != "watcher report" || !strings.Contains(err.Error(), "at most") {
					t.Errorf("unexpected mediation diagnostic: %v", err)
					return
				}
				if diagnostics.Add(1) == 1 {
					close(entered)
					<-release
				}
			}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := m.Close(); err != nil {
					t.Error(err)
				}
			})
			if err := m.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int32
			var oversized []*router.Host
			if stage == "watcher report" {
				for i := range maxProviders + 1 {
					name := fmt.Sprintf("readiness-fixture-%d", i)
					oversized = append(oversized, &router.Host{Name: name, BindingID: "paired:" + name, Wire: router.WireRemote})
				}
			}
			providers.setPairedHosts(func() ([]*router.Host, error) {
				if reads.Add(1) == 1 && stage == "paired read" {
					close(entered)
					<-release
				}
				return oversized, nil
			})
			notified := make(chan struct{})
			go func() {
				providers.notify("test event provider_mediation_readiness_test 7")
				close(notified)
			}()
			awaitPublicationTest(t, ctx, entered, "held mediation "+stage)
			assertMediationCloseJoins(t, ctx, m, unblock)
			awaitPublicationTest(t, ctx, notified, "pre-close provider notification finishing")
			before, reported := reads.Load(), diagnostics.Load()
			providers.notify("test event provider_mediation_readiness_test 8")
			if reads.Load() != before || diagnostics.Load() != reported {
				t.Fatalf("closed mediation ran its notification again: %d reads after %d, %d reports after %d", reads.Load(), before, diagnostics.Load(), reported)
			}
		})
	}
}

func TestMediationReadinessUsesTheRouteContext(t *testing.T) {
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()

	for _, tc := range []struct {
		name  string
		owner context.Context
	}{
		{"no deadline", t.Context()},
		{"owner deadline", ctx},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := readinessTestProvider(t, "mediation-route-context")
			f := newMediationReadinessFixture(t, []providerFile{file}, nil, false, nil)
			replied, release := make(chan context.Context, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			f.mediation.readiness.afterDescribe = func(call context.Context, _ string) {
				select {
				case replied <- call:
				case <-call.Done():
					return
				}
				select {
				case <-release:
				case <-call.Done():
				}
			}
			if err := f.mediation.Start(tc.owner); err != nil {
				t.Fatal(err)
			}
			call := awaitPublicationTest(t, ctx, replied, "verified Describe reply before publication")
			f.mediation.mu.Lock()
			route := f.mediation.routes[file.bindingID()]
			if route == nil {
				f.mediation.mu.Unlock()
				t.Fatal("the checked route is missing")
			}
			routeCtx, ready := route.ctx, route.ready
			f.mediation.mu.Unlock()
			if call != routeCtx || ready {
				t.Fatalf("readiness check did not hold the current route's unpublished reply: same context=%t, ready=%t", call == routeCtx, ready)
			}
			got, gotDeadline := call.Deadline()
			want, wantDeadline := tc.owner.Deadline()
			if gotDeadline != wantDeadline || !got.Equal(want) {
				t.Fatalf("Describe deadline %v (present %t), owner %v (present %t)", got, gotDeadline, want, wantDeadline)
			}
			unblock()
			endpoint := mediatedProviderEndpoint(f.mediation.base, file.bindingID())
			f.awaitResolution(t, ctx, readinessFixtureGuarantee, "", endpoint)
		})
	}
}

func TestMediationReadinessRequiresTheServingProcessAndReadyInference(t *testing.T) {
	if !statusTransportProvesProgram(t) || runtime.GOOS == "darwin" {
		t.Skip("mediated Program proof unavailable")
	}
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	server, err := mediationServerExpectation()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	m := &providerMediation{}
	for _, otherProgram := range []bool{false, true} {
		t.Run(fmt.Sprintf("other program=%t", otherProgram), func(t *testing.T) {
			program := self
			if otherProgram {
				program = copyTestBinary(t, "mediation-other-program")
			}
			dir := t.TempDir()
			endpoint := shortMediationEndpoint(t)
			childCtx, stop := context.WithCancel(ctx)
			cmd := exec.CommandContext(childCtx, program, providerFixtureArg, "inventory", endpoint, dir)
			if err := cmd.Start(); err != nil {
				stop()
				t.Fatal(err)
			}
			t.Cleanup(func() {
				stop()
				// The fixture is a passive listener and runs until its context is cancelled.
				_ = cmd.Wait()
			})
			eventually(t, 3*time.Second, "ordinary child fixture binding its isolated endpoint", func() bool {
				announced, err := os.ReadFile(filepath.Join(dir, "endpoint"))
				return err == nil && string(announced) == endpoint
			})
			if err := m.describeRoute(ctx, endpoint, server); !errors.Is(err, listen.ErrServerUntrusted) {
				t.Fatalf("Describe accepted or misclassified a different serving process: %v", err)
			}
		})
	}

	endpoint := shortMediationEndpoint(t)
	listener, err := listen.ListenFramed(endpoint, listen.Program)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	answered := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			answered <- err
			return
		}
		defer conn.Close()
		call, err := listen.ReceiveFramed(ctx, conn, listen.Program, inferenceservice.MaxFrameBytes)
		if call != nil {
			defer call.Close()
		}
		if err == nil {
			description := wire.Description{Outcome: wire.DescriptionOutcomeDescribed, Program: "readiness-fixture", Version: "1",
				Services: []wire.ServiceState{{Contract: inference.Contract, Readiness: wire.ServiceReadinessNotReady,
					Why: "fixture is still loading", Guarantees: []string{}, Capabilities: map[string]string{}}}}
			dispatcher := wire.EndpointDispatcher{Handler: providerEndpoint1Answer{value: description}}
			var reply []byte
			reply, err = dispatcher.ExchangeFrame(call.Frame)
			if err == nil {
				err = call.Reply(reply)
			}
		}
		answered <- err
	}()
	if err := m.describeRoute(ctx, endpoint, server); err == nil || err.Error() != "mediated inference did not describe a ready service" {
		t.Fatalf("process-bound but non-ready inference counted as ready: %v", err)
	}
	if err := awaitPublicationTest(t, ctx, answered, "actual non-ready Describe reply"); err != nil {
		t.Fatal(err)
	}
}

func assertMediationCloseJoins(t *testing.T, ctx context.Context, m *providerMediation, release func()) {
	t.Helper()
	first, second := make(chan error, 1), make(chan error, 1)
	go func() { first <- m.Close() }()
	eventually(t, time.Second, "first Close setting the shutdown fence", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.closed
	})
	called := make(chan struct{})
	go func() {
		close(called)
		second <- m.Close()
	}()
	awaitPublicationTest(t, ctx, called, "second Close entering")
	select {
	case err := <-first:
		t.Fatalf("first Close returned before the held worker: %v", err)
	case err := <-second:
		t.Fatalf("second Close returned before the held worker: %v", err)
	case <-time.After(mediationCloseQuiet):
	}
	release()
	firstErr := awaitPublicationTest(t, ctx, first, "first Close joining readiness work")
	secondErr := awaitPublicationTest(t, ctx, second, "second Close joining readiness work")
	if firstErr != secondErr {
		t.Fatalf("Close results differ: %v and %v", firstErr, secondErr)
	}
}
