//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
)

func TestWindowsOwnedProviderReadinessUsesTheHeldChild(t *testing.T) {
	ctx := t.Context()
	p, _, program := registry3LegacyFixture(t)
	p.registrationDirectory = nil
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	p.principal = principal
	p.timing = defaultProviderTiming
	const name = "owned-child"
	f := registry3LegacyFile(name, program)
	f.Declaration.Arguments = []string{providerFixtureArg, "chat", providerEndpointToken, t.TempDir()}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[name] = s

	checkRefused := func() {
		t.Helper()
		transport, err := s.readinessTransport(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := providerDescribeEndpoint(transport); !errors.Is(err, listen.ErrServerUntrusted) {
			t.Fatalf("readiness without a live child = %v", err)
		}
	}
	checkRefused()
	s.start()
	t.Cleanup(func() {
		if err := s.halt(); err != nil {
			t.Error(err)
		}
	})
	s.activate()
	eventually(t, runtimeWait, "owned fixture child ready", func() bool { return s.state().Readiness == wire.DeclarationReadinessReady })
	child := s.liveServerChild()
	if child == nil || child.process.PID != s.pid() || child.process.PID == os.Getpid() || child.process.StartTime.IsZero() {
		t.Fatalf("owned child observation: %+v", child)
	}
	transport, err := s.readinessTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if description, _, err := providerDescribeEndpoint(transport); err != nil || description.Outcome != wire.DescriptionOutcomeDescribed {
		t.Fatalf("owned provider readiness = %v, %v", description.Outcome, err)
	}

	// An observation from a retiring supervisor cannot publish even
	// while its exact child still lives.
	p.mu.Lock()
	retiring := p.beginRetirementLocked(name)
	p.mu.Unlock()
	if retiring != s {
		t.Fatal("the fixture did not retire this supervisor")
	}
	before := s.state()
	stale := &providerEndpointReading{accepted: []string{"store:stale"}}
	if s.publishChildReadiness(child, wire.DeclarationReadinessReady, "stale", stale, false) {
		t.Fatal("retired child reached the readiness publisher")
	}
	if after := s.state(); after.Why != before.Why || after.Readiness != before.Readiness || !slices.Equal(after.Accepted, before.Accepted) {
		t.Fatal("retired child published its previous observation")
	}
	if err := s.halt(); err != nil {
		t.Fatal(err)
	}
	if held := s.childServer.Load(); held != nil {
		t.Fatalf("joined child still published: %+v", held)
	}
	checkRefused()
}

func TestWindowsReadinessMidpointFailureDiscardsTheAttempt(t *testing.T) {
	const name = "owned-child"
	const contract = "test/service@1"
	readErr := errors.New("fixture handle status unavailable")
	reads := 0
	child := &providerChildServer{alive: func() (bool, error) {
		reads++
		if reads == 2 {
			return false, readErr
		}
		return true, nil
	}}
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}),
		decide: func(context.Context, string, string, string) bool { return true }}
	s := &providerSupervisor{p: p, stop: make(chan struct{}), readiness: wire.DeclarationReadinessReady,
		file:     providerFile{Declaration: providerDeclaration{Name: name, Resources: []string{"store:new"}}},
		accepted: []string{"store:old"}, endpointDescription: []byte("old")}
	p.supervisors[name] = s
	s.childServer.Store(child)
	if s.liveServerChild() != child {
		t.Fatal("the child did not prove at the start of the attempt")
	}
	observation := providerEndpoint2Fixture()
	observation.Services[0].Readiness = wire.ServiceReadinessReady
	observation.Services[0].Reason = ""
	services := []wire.ServiceState{{Contract: contract, Readiness: wire.ServiceReadinessReady}}
	reading, failed := s.prepareChildEndpointReading(t.Context(), child, services, []string{"new"}, &observation)
	if reading != nil || !failed || reads != 2 {
		t.Fatal("the unavailable midpoint unexpectedly produced a reading")
	}
	if s.publishChildReadiness(child, wire.DeclarationReadinessReady, "", reading, failed) {
		t.Fatal("the failed attempt published Ready after liveness recovered")
	}
	if got := s.state(); got.Readiness != wire.DeclarationReadinessRefused || len(got.Accepted) != 0 || len(got.Described) != 0 || len(s.endpointDescription) != 0 || s.childServer.Load() != child {
		t.Fatalf("failed attempt did not clear the reading and keep child custody: %+v", got)
	}
	if s.liveServerChild() != child {
		t.Fatal("the next attempt did not recover the same child")
	}
	fresh, failed := s.prepareChildEndpointReading(t.Context(), child, services, []string{"new"}, &observation)
	if fresh == nil || failed || !s.publishChildReadiness(child, wire.DeclarationReadinessReady, "", fresh, failed) {
		t.Fatal("the fresh attempt did not publish Ready")
	}
	got := s.state()
	actual, found := s.registrationDescription(s.file.bindingID())
	if got.Readiness != wire.DeclarationReadinessReady || !slices.Equal(got.Accepted, []string{"store:new"}) || len(got.Described) != 1 || got.Described[0].Contract != contract || !found || actual.Version != observation.Version {
		t.Fatalf("fresh readiness, store and endpoint reading were not published together: %+v, %+v", got, actual)
	}
}

type childReadinessFixtureFrames struct{ *providerEndpointFrames }

func (t childReadinessFixtureFrames) ExchangeFrameTimed(frame []byte, _ func(int64) ([]byte, error)) ([]byte, error) {
	return t.ExchangeFrame(frame)
}

func TestWindowsReadinessRequiresLiveChildForFollowupDescribe(t *testing.T) {
	for _, variant := range []string{"inventory", "refused fallback", "live fallback"} {
		t.Run(variant, func(t *testing.T) {
			reads := 0
			child := &providerChildServer{alive: func() (bool, error) {
				reads++
				if reads == 2 && variant != "live fallback" {
					return false, errors.New("fixture handle status unavailable")
				}
				return true, nil
			}}
			contract := "test/service@1"
			next := providerEndpoint2Fixture()
			if variant == "inventory" {
				contract = storageInventorySource
				next.Services[0].Service = contract
				next.Services[0].Readiness = wire.ServiceReadinessReady
				next.Services[0].Reason = ""
			} else {
				next = registration.Description{Outcome: registration.DescriptionOutcomeUnsupported, Reason: "unsupported:not_implemented"}
			}
			legacy := wire.Description{Outcome: wire.DescriptionOutcomeDescribed, Program: "fixture", Version: "v1",
				Services: []wire.ServiceState{{Contract: contract, Readiness: wire.ServiceReadinessReady, Guarantees: []string{}, Capabilities: map[string]string{}}}}
			frames := &providerEndpointFrames{next: providerEndpoint2Answer{value: next}, legacy: providerEndpoint1Answer{value: legacy}}
			s := &providerSupervisor{stop: make(chan struct{}), file: providerFile{Declaration: providerDeclaration{Contracts: []string{contract}}}}
			s.childServer.Store(child)
			transport := &childReadinessTransport{supervisor: s, child: child, transport: childReadinessFixtureFrames{frames}}
			var describeReadback bool
			ready, _ := s.probeEndpointOn(t.Context(), transport, func(_ context.Context, services []wire.ServiceState, stores []string, observation *registration.Description) {
				describeReadback = len(services) != 0 || len(stores) != 0 || observation != nil
			})
			if variant == "live fallback" {
				if ready != wire.DeclarationReadinessReady || !describeReadback || reads != 2 || frames.calls2 != 1 || frames.calls1 != 1 {
					t.Fatalf("trusted fallback = %v, readback %t, reads %d, frames %d/%d", ready, describeReadback, reads, frames.calls2, frames.calls1)
				}
				return
			}
			if _, err := transport.ExchangeFrame([]byte("fixture")); !errors.Is(err, listen.ErrServerUntrusted) {
				t.Fatalf("refused attempt tried another exchange: %v", err)
			}
			if ready != wire.DeclarationReadinessRefused || describeReadback || reads != 2 || frames.calls2 != 1 || frames.calls1 != 0 || s.childServer.Load() != child {
				t.Fatalf("unavailable follow-up = %v, readback %t, reads %d, frames %d/%d", ready, describeReadback, reads, frames.calls2, frames.calls1)
			}
		})
	}
}

func TestWindowsReadinessRechecksAnUnavailableChildObservation(t *testing.T) {
	readErr := errors.New("fixture handle status unavailable")
	reads := 0
	child := &providerChildServer{process: identity.Process{PID: 1, StartTime: time.Unix(1, 0)},
		alive: func() (bool, error) {
			reads++
			if reads == 1 {
				return false, readErr
			}
			return true, nil
		}}
	s := &providerSupervisor{stop: make(chan struct{})}
	s.childServer.Store(child)
	if got := s.liveServerChild(); got != nil || s.childServer.Load() != child {
		t.Fatal("an unreadable liveness check changed the published child")
	}
	if got := s.liveServerChild(); got != child || reads != 2 {
		t.Fatalf("the next check did not recover the same child: %+v, %d reads", got, reads)
	}
}
