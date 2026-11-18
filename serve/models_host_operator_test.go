package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	asksservice "github.com/openabstractions/abstraction-asks/go/application"
	askclient "github.com/openabstractions/abstraction-asks/go/client"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
	inferenceapi "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	hostdeclaration "github.com/openabstractions/abstraction-provider-modelhost/go/declaration"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

type modelHostOperatorFixture struct {
	page     registration.Page
	spec     registration.RegistrationSpec
	expected string
	writes   int
	outcome  registration.Outcome
}

// This adapter keeps per-call contexts on the real generated native channel.
type modelHostOperatorNative struct{ transport listen.FrameClient }

func (f modelHostOperatorNative) Registrations(ctx context.Context, cursor string, limit int64) (registration.Page, error) {
	return registration.NewRegistryV3Client(f.transport.WithContext(ctx)).Registrations(cursor, limit)
}
func (f modelHostOperatorNative) Register(ctx context.Context, spec registration.RegistrationSpec) (registration.Change, error) {
	return registration.NewRegistryV3Client(f.transport.WithContext(ctx)).Register(spec)
}
func (f modelHostOperatorNative) Replace(ctx context.Context, revision string, spec registration.RegistrationSpec) (registration.Change, error) {
	return registration.NewRegistryV3Client(f.transport.WithContext(ctx)).Replace(revision, spec)
}

func (f *modelHostOperatorFixture) Registrations(context.Context, string, int64) (registration.Page, error) {
	return f.page, nil
}
func (f *modelHostOperatorFixture) Register(_ context.Context, spec registration.RegistrationSpec) (registration.Change, error) {
	f.spec = spec
	f.writes++
	return registration.Change{Outcome: f.outcome, Revision: "new"}, nil
}
func (f *modelHostOperatorFixture) Replace(ctx context.Context, expected string, spec registration.RegistrationSpec) (registration.Change, error) {
	f.expected = expected
	return f.Register(ctx, spec)
}
func (*modelHostOperatorFixture) DeclarePinned(context.Context, string, wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	panic("unexpected legacy declaration")
}
func (*modelHostOperatorFixture) ReplacePinned(context.Context, string, wire.PinnedDeclaration) (wire.DeclarationChange, error) {
	panic("unexpected legacy replace")
}
func (*modelHostOperatorFixture) Withdraw(context.Context, string, string) (wire.DeclarationChange, error) {
	panic("unexpected withdrawal")
}

func TestModelHostOperatorConfiguredDefaultJourney(t *testing.T) {
	// Reading the existing configuration supplies the engine; this management
	// invocation contributes no --engine flag and starts no producer child.
	settings := hostSettings{program: filepath.Join(t.TempDir(), "producer.exe"), engine: filepath.Join(t.TempDir(), "configured-engine.exe"), endpoint: "logical"}
	models := []hostedModel{{Name: "m", Store: "store", Object: "object"}}
	old := modelHostDeclaration(settings, models, nil)
	list := wire.DeclarationList{Revision: "legacy", Declarations: []wire.DeclarationState{{Declaration: old}}}
	inherited, configured := readHostDeclaration(list)
	if inherited.engine != settings.engine || len(configured) != 1 {
		t.Fatalf("configured default lost: %+v %+v", inherited, configured)
	}
	f := &modelHostOperatorFixture{page: registration.Page{Outcome: registration.OutcomePage}, outcome: registration.OutcomeApplied}
	w := newWaiting(0)
	defer w.stop()
	writer, err := newModelHostRegistryWriter(context.Background(), f, f)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := declareHost(w, writer, list, inherited, configured, "models host", &out, false, "configured"); err != nil {
		t.Fatal(err)
	}
	if f.writes != 1 || len(f.spec.Providers) != 1 {
		t.Fatalf("typed declaration missing: %+v", f)
	}
	if reason := registrationSpecValid(f.spec); reason != "" {
		t.Fatalf("invalid operator spec: %s", reason)
	}
	facet := f.spec.Providers[0]
	if facet.Endpoint != settings.endpoint || len(facet.Engines) != 1 || facet.Engines[0].Version != "" || len(facet.Recipes) != 1 {
		t.Fatalf("configured claims: %+v", facet)
	}
	if len(facet.Services) < 2 || facet.Services[1] != "abstraction.inference/preload@1" {
		t.Fatalf("preload missing: %+v", facet.Services)
	}
	host := &router.Host{Name: facet.Name}
	setProviderEngineGuide(host, providerFile{Generation: "operator", ProviderFacet: &facet})
	if len(host.Engines) != 1 || len(host.EngineObjects) != 1 || host.EngineObjects[0].Engines[0].Model != "m" {
		t.Fatalf("accepted guide facts: %+v", host)
	}
	// The inert source fixture answers endpoint@2 over the native framing
	// owner. It supplies live readiness independently from configured facts.
	endpoint := shortMediationEndpoint(t)
	if xpc, ok := xpcEndpointFor("model-v1"); ok {
		endpoint = xpc
	}
	listener, err := listen.ListenFramed(endpoint, listen.Program)
	if afUnixOnDarwin(endpoint) {
		assertPIDRefusal(t, err)
		return
	}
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
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		call, err := listen.ReceiveFramed(ctx, conn, listen.Program, providerDescriptionFrameLimit)
		if err != nil {
			answered <- err
			return
		}
		defer call.Close()
		value := registration.Description{Outcome: registration.DescriptionOutcomeDescribed, Program: "fixture", Version: "fixture-live", Services: []registration.ServiceState{{Service: facet.Services[0], Readiness: wire.ServiceReadinessNotReady, Reason: "engine:unobserved", DefinitionHash: (&inferenceapi.ChatDispatcher{}).DescribeServiceDefinitionHash()}}}
		reply, err := (&registration.EndpointV2Dispatcher{Handler: providerEndpoint2Answer{value: value}}).ExchangeFrame(call.Frame)
		if err == nil {
			err = call.Reply(reply)
		}
		answered <- err
	}()
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	calls, endCalls := testWaitContext(t, t.Context())
	t.Cleanup(endCalls)
	legacy, observed, err := providerDescribeEndpoint((listen.FrameClient{Endpoint: endpoint, MaxFrame: providerDescriptionFrameLimit, Server: &listen.ServerExpectation{Principal: principal, Program: program}}).WithContext(calls))
	if err != nil {
		t.Fatal(err)
	}
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if observed == nil || len(observed.Checks) != 0 || facet.Engines[0].Version != "" || legacy.Services[0].Readiness != wire.ServiceReadinessNotReady {
		t.Fatalf("configured facts inferred live verification: %+v %+v", observed, legacy)
	}
	s := &providerSupervisor{p: &runtimeProviders{changes: make(chan struct{})}, file: providerFile{Generation: "operator", ProviderFacet: &facet}}
	s.recordEndpoint(t.Context(), legacy.Services, nil, observed)
	reading, ok := s.registrationDescription(s.file.bindingID())
	if !ok || len(reading.Checks) != 0 || reading.Services[0].Reason != "engine:unobserved" {
		t.Fatalf("native description observation lost: %+v %v", reading, ok)
	}
}

func TestModelHostOperatorConditionalMerge(t *testing.T) {
	program := filepath.Join(t.TempDir(), "producer.exe")
	selected := registration.ProviderFacet{Name: "selected", Endpoint: "pipe:logical", Activation: registration.ActivationOnDemand, Services: []string{"test/service@1"}}
	other := selected
	other.Name = "unrelated"
	current := registration.Registration{Revision: "captured", Spec: registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{other}, Servers: []registration.ServerFacet{{Name: "retained", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid", Modalities: []string{"chat"}}}}}
	f := &modelHostOperatorFixture{page: registration.Page{Outcome: registration.OutcomePage, Registrations: []registration.Registration{current}}, outcome: registration.OutcomeConflict}
	writer, err := newModelHostRegistryWriter(context.Background(), f, f)
	if err != nil {
		t.Fatal(err)
	}
	change, err := writer.WriteConfigured(context.Background(), registration.RegistrationSpec{Program: program, Providers: []registration.ProviderFacet{selected}})
	if err != nil || change.Outcome != wire.DeclarationEditOutcomeConflict || f.expected != "captured" || f.writes != 1 {
		t.Fatalf("conditional update: %+v %+v %v", change, f, err)
	}
	if len(f.spec.Providers) != 2 || f.spec.Providers[0].Name != "unrelated" || len(f.spec.Servers) != 1 {
		t.Fatalf("unrelated facets erased: %+v", f.spec)
	}
}

// modelHostReviewPanel serves the same registry and Book under a distinct,
// fixture-owned native Panel admission. The CLI endpoint retains its own
// operator roster without that Panel image.
func modelHostReviewPanel(t *testing.T, cli *runtimeRegistry, run *selfRegisteredRun, transport listen.FrameClient) (modelHostOperatorNative, *askclient.Operator) {
	t.Helper()
	review, subject := registryObserverFixture(t)
	review.providers, review.operator.providers = cli.providers, cli.providers
	rights := review.operator.credentials.runtimeRights
	rights.applications = run.d

	// Hold the fixture Panel image in the roster. Both receiving hosts
	// still require the real framed caller's matching native process proof.
	panel, err := openPanelImage(t.Context(), fileid.Self, subject.Program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	rights.panels = panelRoster{images: []fileid.Handle{panel}, imagePaths: []string{subject.Program}}
	t.Cleanup(rights.close)

	serve := func(serveHost func(context.Context) error, closeHost func() error) {
		lifetime, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- serveHost(lifetime) }()
		t.Cleanup(func() {
			cancel()
			if err := errors.Join(closeHost(), <-done); err != nil {
				t.Error(err)
			}
		})
	}
	registryEndpoint := shortMediationEndpoint(t)
	registryHost, err := listenRegistry(registryEndpoint, review, subject.Account, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	serve(registryHost.Serve, registryHost.Close)
	registryTransport := transport
	registryTransport.Endpoint = registryEndpoint

	asksEndpoint := shortMediationEndpoint(t)
	questions, err := asksservice.Listen(asksEndpoint, run.f.a.book)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = questions.Close() })
	operator := &runtimeAsks{rights: rights}
	changes := &rightsChanges{r: rights}
	if err := questions.EnableOperator(operator.authorizeOperator); err != nil {
		t.Fatal(err)
	}
	if err := questions.EnableOperatorAnswers(changes.authorizeAnswer); err != nil {
		t.Fatal(err)
	}
	serve(questions.Serve, questions.Close)
	transport.Endpoint = asksEndpoint
	return modelHostOperatorNative{registryTransport}, askclient.NewOperatorWithTransport(transport)
}

func TestModelHostOperatorUnsignedNativePersonKeep(t *testing.T) {
	requireNativeModelHostRegistration(t)
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current native transport")
	}
	// A real unsigned PE in temporary source-fixture state; no installed image
	// or fabricated publisher/signature evidence participates in admission.
	program := recordingModelHost(t, t.TempDir())
	record := filepath.Join(t.TempDir(), "executed")
	t.Setenv("STANDIN_ARGS", record)
	run := newSelfRegisteredRun(t)
	if err := run.d.attachApplicationV3(run.ctx, registration1459Decoder); err != nil {
		t.Fatal(err)
	}
	r, caller := registryObserverFixture(t)
	r.operator.credentials.runtimeRights.applications = run.d
	// The runtime's config owners, as production wires them: the model host
	// facet names model_context, and Keep grants that read.
	rights := r.operator.credentials.runtimeRights
	if err := rights.policy.RegisterAction(host.ConfigKeyReadAction); err != nil {
		t.Fatal(err)
	}
	run.d.programConfigKeyKnown = func(key string) bool {
		return slices.ContainsFunc(configwire.ConfigKeyDescriptors(), func(v configwire.KeyDescriptor) bool { return v.Key == key })
	}
	run.d.programConfigKeep = rights.keepProviderConfig
	run.d.programConfigRemove = rights.removeProviderConfig
	run.d.programConfigReconcile = rights.retireProviderConfigChecked
	t.Cleanup(run.d.followProviderConfig(run.ctx))
	r.providers.registrationDirectory = func() *applicationDirectory { return run.d }
	r.providers.installation = ""
	endpoint := shortMediationEndpoint(t)
	served, err := listenRegistry(endpoint, r, caller.Account, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- served.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		_ = served.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	native := modelHostOperatorNative{listen.FrameClient{Endpoint: endpoint, MaxFrame: 1 << 20, Server: &listen.ServerExpectation{Principal: principal, Program: self}}}
	// The writer reads its registrations within the test's wait deadline;
	// each later edit carries its own call's deadline.
	calls, endCalls := testWaitContext(t, t.Context())
	t.Cleanup(endCalls)
	legacy := &modelHostOperatorFixture{}
	writer, err := newModelHostRegistryWriter(calls, legacy, native)
	if err != nil {
		t.Fatal(err)
	}
	settings := hostSettings{program: program, endpoint: "configured-native", engine: filepath.Join(t.TempDir(), "explicit-configured-engine.exe")}
	var output bytes.Buffer
	w := newWaiting(10 * time.Second)
	defer w.stop()
	if err := declareHost(w, writer, wire.DeclarationList{}, settings, []hostedModel{{Name: "m", Store: "store", Object: "object"}}, "models host", &output, false, "configured"); err != nil {
		t.Fatal(err)
	}
	page, err := native.Registrations(t.Context(), "", 64)
	if err != nil || page.Outcome != registration.OutcomePage || len(page.Registrations) != 1 {
		t.Fatalf("native pending readback: %+v %v", page, err)
	}
	pending := page.Registrations[0]
	if pending.Source != registration.SourceOperator || pending.State != registration.StatePendingApproval || pending.Verification != registration.VerificationUnverified || pending.Publisher != nil || len(pending.Checks) != 0 || pending.Spec.Providers[0].Engines[0].Version != "" {
		t.Fatalf("unsigned configured claims: %+v", pending)
	}
	question := programKeepQuestion(t, run, pending.Key)
	if question.PublisherTrusted || question.Publisher != "" {
		t.Fatalf("unsigned question invented publisher: %+v", question)
	}
	answer(t, run.f, question.ID, "keep")
	waitDirectory(t, run.d, func() bool {
		row, ok := programRegistrationNow(run.d, pending.Key)
		return ok && row.State == registration.StateEnabled
	})
	page, err = native.Registrations(t.Context(), "", 64)
	if err != nil || len(page.Registrations) != 1 {
		t.Fatal(page, err)
	}
	kept := page.Registrations[0]
	if kept.State != registration.StateEnabled || kept.Verification != registration.VerificationUnverified || kept.Publisher != nil || len(kept.Checks) != 0 || kept.Spec.Providers[0].Engines[0].Version != "" {
		t.Fatalf("Keep invented verification: %+v", kept)
	}
	if !slices.Equal(kept.Spec.Providers[0].ConfigKeys, hostdeclaration.ChatConfigKeys()) {
		t.Fatalf("kept model host config keys %v", kept.Spec.Providers[0].ConfigKeys)
	}
	if rule := rights.policy.ReadRule(rwire.Subject{Account: rights.owner, Program: kept.Spec.Program}, host.ConfigKeyReadAction, "model_context"); rule.Outcome != rwire.RuleReadOutcomeFound {
		t.Fatalf("Keep wrote no model_context read rule: %+v", rule)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("registration/Keep launched the fixture: %v", err)
	}
}
