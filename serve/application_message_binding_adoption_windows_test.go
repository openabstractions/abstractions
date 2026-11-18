//go:build windows

package main

import (
	"bytes"
	"context"
	"errors"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
)

func TestNativeKeepJoinsDisplacedStartupPublication(t *testing.T) {
	run := agent1478Fixture(t)
	const agent = "adoption-agent"
	agent1478Register(t, run, agent, run.f.answerer.Program)
	client, _, _ := activationReconcileNativeClient(t, run)
	initial, err := client.ReadAgentEnrollment(agent)
	if err != nil || initial.Enrollment == nil || initial.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatalf("initial enrollment: %+v %v", initial, err)
	}

	provider, registry, _ := registry3LegacyFixture(t)
	host := iwire.HostEntry{Name: "adoption-route", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, provider.installation, newHostFile(host, declaredByOperator))
	r := run.f.a.rights
	if err := r.policy.RegisterAction(inference.ActionComplete); err != nil {
		t.Fatal(err)
	}
	resource := inference.ResourceHost(host.Name)
	if err := r.policy.Set(r.self(), inference.ActionComplete, resource, true); err != nil {
		t.Fatal(err)
	}
	view, err := provider.hostBindingView(run.ctx)
	if err != nil || !view[host.Name].serving || view[host.Name].binding == "" {
		t.Fatalf("fixture route: %+v %v", view[host.Name], err)
	}
	wantRoute := view[host.Name]
	provider.hostBindings = &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	b := provider.hostBindings
	r.policy.CurrentHostBinding = b.currentHostBinding
	registry.hostBindingOwner.Store(provider)
	run.d.hostBindingOwner.Store(provider)
	claimed, finishSave := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(finishSave) }) }
	defer release()
	r.policy.Audit = &hostCarryAudit{AuditLog: r.policy.Audit, before: func() {
		close(claimed)
		<-finishSave
	}}
	ctx, cancel := context.WithTimeout(run.ctx, listen.DefaultFrameTimeout)
	defer cancel()
	adoption := make(chan error, 1)
	go func() { adoption <- provider.reconcileHostBindings(ctx, true) }()
	select {
	case <-claimed:
	case err := <-adoption:
		t.Fatalf("Rights adoption did not reach its write: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	claim := b.current.Load()
	if claim == nil || !claim.adopting {
		t.Fatal("fixture did not hold the native adoption claim")
	}
	entered := make(chan struct{})
	var admission sync.Once
	operator := run.d.operator
	run.d.operator = func(program string) bool {
		allowed := operator(program)
		if allowed {
			admission.Do(func() { close(entered) })
		}
		return allowed
	}
	type reply struct {
		value applications.AgentEnrollmentResult
		err   error
	}
	result := make(chan reply, 1)
	go func() {
		v, err := client.SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: agent, ExpectedRevision: initial.Enrollment.Revision, Enabled: true})
		result <- reply{v, err}
	}()
	select {
	case <-entered:
	case got := <-result:
		t.Fatalf("Keep did not reach native admission: %+v %v", got.value, got.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if !run.d.mu.TryLock() {
		t.Fatal("Keep held the Registry lock during adoption")
	}
	_, wrote := run.d.unconfirmed[agent]
	run.d.mu.Unlock()
	if wrote {
		t.Fatal("the waiting Keep wrote state")
	}
	if displaced := b.fence(0); displaced == nil || displaced == claim || !displaced.adopting {
		t.Fatal("the new generation did not displace the active adoption claim")
	}
	select {
	case <-b.startedView:
		t.Fatal("a displaced publication signaled readiness")
	default:
	}
	release()
	select {
	case got := <-result:
		if got.err != nil || got.value.Outcome != applications.OutcomeApplied || got.value.Enrollment == nil ||
			got.value.Enrollment.State != applications.AgentEnrollmentStatePending {
			t.Fatalf("one native Keep after adoption: %+v %v", got.value, got.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-adoption:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Keep's Registry write can already have invalidated the live view. The
	// reconciliation owner records the exact last successful publication.
	b.mu.Lock()
	published, route := b.firstView, b.previous[host.Name]
	b.mu.Unlock()
	if !published || route != wantRoute {
		t.Fatalf("startup publication = %+v (completed=%t), want %+v", route, published, wantRoute)
	}
	question := agent1478Question(t, run, agent)
	if !question.Pending() {
		t.Fatal("successful Keep did not ask a live question")
	}
}

func TestNativeKeepAfterRightsRecoveryOfFirstRegistryView(t *testing.T) {
	run := agent1478Fixture(t)
	const agent = "rights-recovery-agent"
	agent1478Register(t, run, agent, run.f.answerer.Program)
	client, _, _ := activationReconcileNativeClient(t, run)
	initial, err := client.ReadAgentEnrollment(agent)
	if err != nil || initial.Enrollment == nil || initial.Enrollment.State != applications.AgentEnrollmentStateNone {
		t.Fatalf("initial enrollment: %+v %v", initial, err)
	}
	p, registry, _ := registry3LegacyFixture(t)
	host := iwire.HostEntry{Name: "rights-recovery-host", Hosted: true, Kind: router.WireOpenAICompatible, Base: "https://fixture.invalid"}
	registry3WriteLegacy(t, p.installation, newHostFile(host, declaredByOperator))
	r := run.f.a.rights
	resource := inference.ResourceHost(host.Name)
	if err := r.policy.Set(r.self(), inference.ActionComplete, resource, true); err != nil {
		t.Fatal(err)
	}
	view, err := p.hostBindingView(run.ctx)
	if err != nil || !view[host.Name].serving || view[host.Name].binding == "" {
		t.Fatalf("fixture route: %+v %v", view[host.Name], err)
	}
	wantRoute := view[host.Name]
	b := &runtimeHostBindings{rights: r, startedView: make(chan struct{}), startedRights: make(chan struct{}), recovery: make(chan struct{}, 1)}
	p.hostBindings = b
	r.policy.CurrentHostBinding = b.currentHostBinding
	registry.hostBindingOwner.Store(p)
	run.d.hostBindingOwner.Store(p)
	original, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	broken := []byte("{")
	if err := os.WriteFile(r.path, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.reconcileHostBindings(run.ctx, true); err == nil {
		t.Fatal("the unreadable Rights policy did not report an adoption failure")
	}
	select {
	case <-b.startedView:
	default:
		t.Fatal("Rights failure kept the exact Registry view unpublished")
	}
	select {
	case <-p.hostRightsReadyAfter(b.startedView):
		t.Fatal("Rights-dependent startup work became ready while policy was unreadable")
	default:
	}
	publication := b.current.Load()
	if publication == nil || publication.view[host.Name] != wantRoute || publication.adopted || !publication.rightsPending {
		t.Fatalf("first Registry publication: %+v", publication)
	}
	if binding, known := b.currentHostBinding(host.Name); known || binding != "" {
		t.Fatalf("degraded Registry view supplied Rights proof: %q, %t", binding, known)
	}
	if saved, err := os.ReadFile(r.path); err != nil || !bytes.Equal(saved, broken) {
		t.Fatalf("failed adoption rewrote Rights: %v", err)
	}
	_, stopRightsWatch := startInferenceRightsRecovery(r, b)
	defer stopRightsWatch()
	ctx, cancel := testWaitContext(t, run.ctx)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		b.recover(ctx, func(ctx context.Context) {
			if err := p.reconcileHostBindings(ctx, false); err != nil && ctx.Err() == nil {
				t.Error(err)
			}
		})
	}()
	defer func() { cancel(); <-settled }()
	if err := os.WriteFile(r.path, original, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.hostRightsReadyAfter(b.startedView):
	case <-ctx.Done():
		t.Fatal("checked Rights restoration did not wake adoption")
	}
	if binding, known := b.currentHostBinding(host.Name); !known || binding != wantRoute.binding {
		t.Fatalf("restored Rights binding: %q, %t", binding, known)
	}
	if got := r.policy.Decide(r.self(), inference.ActionComplete, resource); got.Outcome != rights.DecisionOutcomePermitted {
		t.Fatalf("Rights recovery lost the original permit: %+v", got)
	}
	got, err := client.SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: agent, ExpectedRevision: initial.Enrollment.Revision, Enabled: true})
	if err != nil || got.Outcome != applications.OutcomeApplied || got.Enrollment == nil || got.Enrollment.State != applications.AgentEnrollmentStatePending {
		t.Fatalf("native Keep after policy restoration: %+v %v", got, err)
	}
}

func TestNativeBoundCatalogueKeepRechecksPanelAfterStartupAdoption(t *testing.T) {
	run := agent1478Fixture(t)
	agent1478Register(t, run, catalogueAgentApplication, run.f.answerer.Program)
	client, _, _ := activationReconcileNativeClient(t, run)
	p, _, _ := registry3LegacyFixture(t)
	r := run.f.a.rights
	b := &runtimeHostBindings{rights: r, startedView: make(chan struct{})}
	p.hostBindings = b
	r.policy.CurrentHostBinding = b.currentHostBinding
	run.d.hostBindingOwner.Store(p)
	b.current.Store(&hostBindingPublication{adopting: true})

	checked, withdrawn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	run.d.connectPeer = func(_ context.Context, peer *identity.Peer) bool {
		if peer == nil {
			return false
		}
		select {
		case <-withdrawn:
			return false
		default:
			once.Do(func() { close(checked) })
			return true
		}
	}
	run.d.agentImage = func(context.Context, string, string) (applicationAgentImage, error) {
		t.Error("Keep read the agent image after the Panel proof was withdrawn")
		return applicationAgentImage{}, errors.New("fixture image must not be read")
	}
	questions := agentQuestionCount(t, run)
	type reply struct {
		value applications.AgentEnrollmentResult
		err   error
	}
	out := make(chan reply, 1)
	go func() {
		bind := true
		value, err := client.SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: catalogueAgentApplication, Enabled: true, BindCatalogueHost: &bind})
		out <- reply{value, err}
	}()
	ctx, cancel := context.WithTimeout(run.ctx, listen.DefaultFrameTimeout)
	defer cancel()
	select {
	case <-checked:
	case got := <-out:
		t.Fatalf("initial Panel proof was not checked: %+v %v", got.value, got.err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(withdrawn)
	b.current.Store(&hostBindingPublication{})
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-out:
		if got.err != nil || got.value.Outcome != applications.OutcomeForbidden || got.value.Reason != "catalogue_host" || got.value.Enrollment != nil {
			t.Fatalf("Keep after Panel proof withdrawal: %+v %v", got.value, got.err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	run.d.mu.Lock()
	_, wrote := run.d.unconfirmed[catalogueAgentApplication]
	run.d.mu.Unlock()
	if wrote || agentQuestionCount(t, run) != questions {
		t.Fatal("Keep changed enrollment or issued a question after Panel proof withdrawal")
	}
}

func TestNativeKeepAndRegisterDeadlineDuringStartupAdoptionWritesNothing(t *testing.T) {
	run := agent1478Fixture(t)
	const agent = "adoption-deadline-agent"
	agent1478Register(t, run, agent, run.f.answerer.Program)
	_, endpoint, _ := activationReconcileNativeClient(t, run)
	b := &runtimeHostBindings{startedView: make(chan struct{})}
	beforeRefusals := &hostBindingPublication{view: hostBindingView{}}
	b.current.Store(beforeRefusals)
	provider := &runtimeProviders{hostBindings: b}
	run.d.hostBindingOwner.Store(provider)
	server := runtimeExpectation(t)
	frameClient := listen.FrameClient{Endpoint: endpoint, Server: &server}
	transport := frameClient.WithContext(run.ctx)
	legacy := wire.NewApplicationsClient(transport)
	if result, err := legacy.Register(wire.ApplicationDescriptor{Name: "!", Program: run.f.answerer.Program, Title: "Invalid agent"}); err != nil || result.Outcome != wire.ApplicationOutcomeInvalid {
		t.Fatalf("invalid registration: %+v %v", result, err)
	}
	check := run.d.decide
	run.d.decide = func(context.Context, rights.Subject, string, string) (bool, error) { return false, nil }
	refusedRegister, registerErr := legacy.Register(wire.ApplicationDescriptor{Name: "denied-agent", Program: run.f.answerer.Program, Title: "Denied agent"})
	refusedKeep, keepErr := applications.NewApplicationsClient(transport).SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: agent, Enabled: true})
	run.d.decide = check
	if registerErr != nil || refusedRegister.Outcome != wire.ApplicationOutcomeForbidden || keepErr != nil || refusedKeep.Outcome != applications.OutcomeForbidden {
		t.Fatalf("denied native Register or Keep: %+v %v, %+v %v", refusedRegister, registerErr, refusedKeep, keepErr)
	}
	if b.current.Load() != beforeRefusals {
		t.Fatal("an ineligible native registration or Keep displaced publication")
	}
	b.current.Store(&hostBindingPublication{adopting: true})
	// Advertise a shorter caller deadline than the underlying pipe budget.
	// The serving loop suppresses a reply when the advertised deadline ends.
	const adoptionDeadline = 80 * time.Millisecond
	exchange := remoteFixtureTransport(func(frame []byte) ([]byte, error) {
		budget := int64(adoptionDeadline / time.Millisecond)
		request, err := wire.RetimedFrame(frame, &budget)
		if err != nil {
			return nil, err
		}
		started := time.Now()
		reply, err := transport.ExchangeFrame(request)
		if time.Since(started) < adoptionDeadline {
			t.Error("the native response refused before the caller's adoption deadline")
		}
		return reply, err
	})
	read := func(name string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(run.d.dir, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return data
	}
	files := []string{applicationPinsFile, selfRegisteredFile, "descriptors.json"}
	before := make(map[string][]byte, len(files))
	for _, name := range files {
		before[name] = read(name)
	}
	questions := agentQuestionCount(t, run)
	got, err := applications.NewApplicationsClient(exchange).SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: agent, Enabled: true})
	if !errors.Is(err, io.EOF) || got.Enrollment != nil {
		t.Fatalf("expired Keep wire response: %+v %v", got, err)
	}
	register, err := wire.NewApplicationsClient(exchange).Register(wire.ApplicationDescriptor{Name: "late-agent", Program: run.f.answerer.Program, Title: "Late agent"})
	if !errors.Is(err, io.EOF) || register.Outcome != 0 {
		t.Fatalf("expired Register wire response: %+v %v", register, err)
	}
	caller, stopCaller := context.WithTimeout(run.ctx, adoptionDeadline)
	defer stopCaller()
	got, err = applications.NewApplicationsClient(frameClient.WithContext(caller)).SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: agent, Enabled: true})
	if !errors.Is(err, context.DeadlineExceeded) || got.Enrollment != nil {
		t.Fatalf("expired Keep client context: %+v %v", got, err)
	}
	if err := provider.Close(); err != nil {
		t.Fatal(err)
	}
	// After startup shuts down, the same native endpoint can carry its typed
	// refusal to a caller whose frame remains live.
	got, err = applications.NewApplicationsClient(transport).SetAgentEnrollment(applications.AgentEnrollmentRequest{Application: agent, Enabled: true})
	if err != nil || got.Outcome != applications.OutcomeUnavailable || got.Reason != "state" || got.Enrollment != nil {
		t.Fatalf("Keep after adoption shutdown: %+v %v", got, err)
	}
	register, err = legacy.Register(wire.ApplicationDescriptor{Name: "late-agent", Program: run.f.answerer.Program, Title: "Late agent"})
	if err != nil || register.Outcome != wire.ApplicationOutcomeUnavailable || register.Reason != "persistence" {
		t.Fatalf("Register after adoption shutdown: %+v %v", register, err)
	}
	for _, name := range files {
		if after := read(name); (before[name] == nil) != (after == nil) || !bytes.Equal(before[name], after) {
			t.Fatalf("expired request changed %s", name)
		}
	}
	if agentQuestionCount(t, run) != questions {
		t.Fatal("expired request opened a Keep question")
	}
	select {
	case <-b.startedView:
		if provider.startupHostViewLive() {
			t.Fatal("a shutdown wake claimed a live publication")
		}
	default:
		t.Fatal("shutdown did not release waiters")
	}
}

func TestNativeLegacyRegisterWritesNothingUntilStartupAdoptionEnds(t *testing.T) {
	self, err := identity.Self()
	if err != nil {
		t.Fatal(err)
	}
	account, err := self.Account()
	if err != nil {
		t.Fatal(err)
	}
	operator := testProgram(t)
	program := copyTestBinary(t, "oa-claude-integration")
	entry := wire.ApplicationDescriptor{Name: "oa-claude-integration", Program: identity.CanonicalProgramPath(program), Title: "Claude"}
	for _, mode := range []string{"message publication", "plain registration", "existing descriptor pin"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := runtimeTestContext(t, t.Context())
			defer cancel()
			state := t.TempDir()
			open := func() *applicationDirectory {
				t.Helper()
				d, err := openTestApplications(state, account, func(_ context.Context, caller rights.Subject, _, _ string) (bool, error) {
					return caller.Account == account && oasetup.SamePrograms(caller.Program, operator), nil
				})
				if err != nil {
					t.Fatal(err)
				}
				return d
			}
			d := open()
			bindings := &runtimeHostBindings{}
			d.hostBindingOwner.Store(&runtimeProviders{hostBindings: bindings})
			blocks := make(chan bool, 2)
			if mode == "message publication" {
				d.messageBlock = func(context.Context, string) error {
					current := bindings.current.Load()
					blocks <- current != nil && current.pending > 0 && !current.adopting
					return nil
				}
			}
			if mode == "existing descriptor pin" {
				if change, _ := d.addDescriptorPinned(ctx, entry, nil, nil); change.Outcome != wire.ApplicationOutcomeApplied {
					t.Fatalf("seed a descriptor saved before image pins: %+v", change)
				}
			}
			endpoint := fullEndpoint(t, "legacy-registration-"+d.epoch[:12])
			host, err := listenApplications(endpoint, d, account, nil)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- host.Serve(ctx) }()
			defer func() {
				cancel()
				if err := errors.Join(host.Close(), awaitStopped(t, done, "legacy registration listener")); err != nil {
					t.Error(err)
				}
			}()
			server := runtimeExpectation(t)
			apps := wire.NewApplicationsClient(listen.FrameClient{Endpoint: endpoint, Server: &server}.WithContext(ctx))
			register := func(expected wire.ApplicationOutcome, reason string) {
				t.Helper()
				change, err := apps.Register(entry)
				if err != nil || change.Outcome != expected || change.Reason != reason {
					t.Fatalf("Register = %+v, %v; want %v %q", change, err, expected, reason)
				}
			}
			files := []string{applicationPinsFile, selfRegisteredFile, "descriptors.json"}
			read := func(name string) []byte {
				t.Helper()
				b, err := os.ReadFile(filepath.Join(d.dir, name))
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				return b
			}
			before := make(map[string][]byte, len(files))
			for _, name := range files {
				before[name] = read(name)
			}
			bindings.current.Store(&hostBindingPublication{adopting: true})
			waiting := make(chan struct{}, 1)
			signal := func() {
				select {
				case waiting <- struct{}{}:
				default:
				}
			}
			bindings.adoptionWaits.Store(&signal)
			type answer struct {
				change wire.ApplicationChange
				err    error
			}
			waited := make(chan answer, 1)
			go func() {
				change, err := apps.Register(entry)
				waited <- answer{change, err}
			}()
			select {
			case <-waiting:
			case got := <-waited:
				t.Fatalf("the registration answered during the adoption: %+v %v", got.change, got.err)
			case <-ctx.Done():
				t.Fatal("the registration never met the adoption")
			}
			for _, name := range files {
				if after := read(name); (before[name] == nil) != (after == nil) || !bytes.Equal(before[name], after) {
					t.Fatalf("a registration waiting for the adoption changed %s", name)
				}
			}
			select {
			case <-blocks:
				t.Fatal("a registration waiting for the adoption reached message retirement")
			default:
			}
			bindings.swapCurrent(bindings.current.Load(), &hostBindingPublication{})
			if got := <-waited; got.err != nil || got.change.Outcome != wire.ApplicationOutcomeApplied {
				t.Fatalf("the registration after the adoption: %+v %v", got.change, got.err)
			}
			register(wire.ApplicationOutcomeApplied, "")
			if mode == "message publication" && (len(blocks) != 1 || !<-blocks) {
				t.Fatal("registration did not hold one fence through message retirement")
			}
			if current := bindings.current.Load(); current == nil || current.pending != 0 {
				t.Fatal("registration did not release its startup mutation fence")
			}
			reopened := open()
			if got := reopened.descriptors[entry.Name]; !oasetup.SamePrograms(got.Program, program) || got.Title != entry.Title {
				t.Fatalf("unexpected persisted descriptor: %+v", got)
			}
			if pin := reopened.pins[entry.Name]; !pin.valid() || !oasetup.SamePrograms(pin.Program, program) || reopened.unconfirmed[entry.Name].Removing {
				t.Fatal("registration did not settle with its exact image pin")
			}
		})
	}
}
