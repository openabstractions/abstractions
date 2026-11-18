package main

import (
	"context"
	"os"
	"testing"
	"testing/synctest"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/listen"
	inference "github.com/openabstractions/abstraction-inference/go"
	iwire "github.com/openabstractions/abstraction-inference/go/abstraction/inference/api"
	router "github.com/openabstractions/abstraction-router/go"
)

// newNativeAdmitTestProvider builds a runtimeProviders holding one on-demand
// native chat declaration, and the router.Host nativeInferenceHosts would
// build for it, without launching any real process: the supervisor's
// readiness is driven directly by the test through s.set, exactly as a real
// probe would drive it after a launch (mirrors newLendingTestProvider in
// runtime_lending_test.go).
func newNativeAdmitTestProvider(t *testing.T, name string) (*runtimeProviders, *providerSupervisor, *router.Host) {
	t.Helper()
	p := &runtimeProviders{supervisors: map[string]*providerSupervisor{}, changes: make(chan struct{}), report: func(error) {}}
	f := providerFile{Declaration: providerDeclaration{Name: name, Program: "unused", Endpoint: "oa-test-native-" + name,
		Transport: transportNative, Contracts: []string{inference.Contract}, Models: []string{"owner/fixture-model"}, Activation: wire.ActivationOnDemand.String()}}
	s := newFixtureProviderSupervisor(t, p, f)
	p.supervisors[name] = s
	host, err := router.NewNative(name, f.Declaration.Endpoint, listen.ServerExpectation{}, f.Declaration.Models, nil)
	if err != nil {
		t.Fatal(err)
	}
	host.BindingID = f.bindingID()
	return p, s, host
}

// A host already ready costs a Start nothing beyond the read: FAC-R8's "a
// provider that is ready costs a call nothing beyond the description read."
func TestNativeAdmitFastReadySucceedsFirstCall(t *testing.T) {
	p, s, host := newNativeAdmitTestProvider(t, "fast")
	s.set(wire.DeclarationReadinessReady, "")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reason, ok := p.nativeAdmit(inference.WithAdmissionProfile(ctx, router.ProfileChat), host, "owner/fixture-model")
	if !ok || reason != "" {
		t.Fatalf("fast provider: ok=%v reason=%q", ok, reason)
	}
	if activated(s) {
		t.Fatalf("a ready provider was activated")
	}
}

// FAC-R8: the first chat@1 Start that reaches an on-demand declared native
// provider's OA endpoint activates its launch and waits for readiness inside
// the caller's own deadline. A caller whose deadline passes first reads
// unavailable with reason activating:<name>, the launch continues, and the
// next call finds the provider ready, exactly as the lending forward's
// lendingProvider behaves.
func TestNativeAdmitActivatingThenReadyOnLaterCall(t *testing.T) {
	p, s, host := newNativeAdmitTestProvider(t, "slow")

	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	reason, ok := p.nativeAdmit(inference.WithAdmissionProfile(shortCtx, router.ProfileChat), host, "owner/fixture-model")
	if ok || reason != "activating:slow" {
		t.Fatalf("first call under a short deadline: ok=%v reason=%q, want activating:slow", ok, reason)
	}
	if !activated(s) {
		t.Fatalf("the launch was not activated")
	}

	// The launch keeps running in the background; a later call with room to
	// wait finds it ready.
	// The provider becomes ready while the later call waits, simulating a
	// slow-starting on-demand provider. Readiness comes only after the first
	// answer, which a loaded machine can delay past any fixed sleep.
	go func() {
		time.Sleep(150 * time.Millisecond)
		s.set(wire.DeclarationReadinessReady, "")
	}()
	laterCtx, cancel2 := runtimeTestContext(t, context.Background())
	defer cancel2()
	reason, ok = p.nativeAdmit(inference.WithAdmissionProfile(laterCtx, router.ProfileChat), host, "owner/fixture-model")
	if !ok || reason != "" {
		t.Fatalf("later call: ok=%v reason=%q", ok, reason)
	}
}

type nativeAdmissionSample struct {
	reason string
	ready  bool
}

func TestNativeAdmitDoesNotActivateAnUpdatedBindingUnderTheSameName(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s, host := newNativeAdmitTestProvider(t, "same-name")
		previous := s.file
		previous.Generation = "prior-generation"
		host.BindingID = previous.bindingID()
		if host.BindingID == s.file.bindingID() {
			t.Fatal("fixture did not produce two distinct bindings")
		}

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ctx = inference.WithAdmissionProfile(ctx, router.ProfileChat)
		result := make(chan nativeAdmissionSample, 1)
		go func() {
			reason, ready := p.nativeAdmit(ctx, host, "owner/fixture-model")
			result <- nativeAdmissionSample{reason, ready}
		}()
		synctest.Wait()
		select {
		case got := <-result:
			if got.ready || got.reason != "the declared native provider is gone" {
				t.Fatalf("stale selection was admitted: %+v", got)
			}
		default:
			t.Fatal("stale selection waited for a provider")
		}
		if activated(s) {
			t.Fatal("stale selection started the current provider")
		}

		host.BindingID = s.file.bindingID()
		s.set(wire.DeclarationReadinessReady, "")
		if reason, ok := p.nativeAdmit(ctx, host, "owner/fixture-model"); !ok || reason != "" {
			t.Fatalf("matching ready selection: ready=%v, reason=%q", ok, reason)
		}
	})
}

func TestPreparedNativeActivationDoesNotWakeAReplacedLaunch(t *testing.T) {
	p, s, _ := newNativeAdmitTestProvider(t, "prepared-generation")
	s.mu.Lock()
	generation := s.activationGeneration
	s.mu.Unlock()
	lookup := func() (*providerSupervisor, string) { return s, "" }
	waits := 0
	ready, why := p.awaitProviderActivation(t.Context(), lookup, &generation, func() {
		waits++
		s.set(wire.DeclarationReadinessRestarting, "exited")
	})
	if ready != nil || why != "provider:closed" || waits != 1 || activated(s) {
		t.Fatalf("old prepared launch: ready=%v, why=%q, waits=%d, wanted=%v", ready != nil, why, waits, activated(s))
	}
	ready, why = p.awaitProviderActivation(t.Context(), lookup, &generation, nil)
	if ready != nil || why != "invalid" || activated(s) {
		t.Fatalf("expired generation: ready=%v, why=%q, wanted=%v", ready != nil, why, activated(s))
	}
}

func TestNativeAdmitWithoutDeadlineWaitsForItsReadyEvent(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s, host := newNativeAdmitTestProvider(t, "slow")
		ctx := inference.WithAdmissionProfile(t.Context(), router.ProfileChat)
		result := make(chan nativeAdmissionSample, 1)
		go func() {
			reason, ready := p.nativeAdmit(ctx, host, "owner/fixture-model")
			result <- nativeAdmissionSample{reason, ready}
		}()
		<-s.wanted
		// Advance virtual time beyond the retired FAC-R8 launch ceiling.
		const pastFormerCeiling = 31 * time.Second
		time.Sleep(pastFormerCeiling)
		synctest.Wait()
		select {
		case admission := <-result:
			t.Fatalf("admission ended before any launch outcome: %+v", admission)
		default:
		}
		s.set(wire.DeclarationReadinessReady, "")
		if admission := <-result; !admission.ready || admission.reason != "" {
			t.Fatalf("ready admission: %+v", admission)
		}
	})
}

func TestNativeAdmitReturnsItsLaunchExitEvenAfterASuccessorIsReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s, host := newNativeAdmitTestProvider(t, "crashing")
		ctx := inference.WithAdmissionProfile(t.Context(), router.ProfileChat)
		result := make(chan nativeAdmissionSample, 1)
		go func() {
			reason, ready := p.nativeAdmit(ctx, host, "owner/fixture-model")
			result <- nativeAdmissionSample{reason, ready}
		}()
		<-s.wanted
		s.set(wire.DeclarationReadinessStarting, "launched")
		s.set(wire.DeclarationReadinessRestarting, "exited:exit status 42")
		s.set(wire.DeclarationReadinessStarting, "launched")
		s.set(wire.DeclarationReadinessReady, "")
		if admission := <-result; admission.ready || admission.reason != "provider:closed" {
			t.Fatalf("waiting admission lost its launch exit: %+v", admission)
		}
		if reason, ok := p.nativeAdmit(ctx, host, "owner/fixture-model"); !ok || reason != "" {
			t.Fatalf("later admission on the ready successor: ok=%v reason=%q", ok, reason)
		}
	})
}

func TestProviderAdmissionOrdersLaunchOutcomeBeforeReadingCallerDeadline(t *testing.T) {
	const readyWait = time.Second
	const contractReason = "contract:" + inference.Contract + ":engine:loading"
	for _, tc := range []struct {
		name          string
		deadlineFirst bool
		readiness     wire.DeclarationReadiness
		reason        string
		want          string
	}{
		{"failure first", false, wire.DeclarationReadinessNotReady, contractReason, contractReason},
		{"deadline before failure", true, wire.DeclarationReadinessNotReady, contractReason, "activating:ordered"},
		{"ready first", false, wire.DeclarationReadinessReady, "", "caller"},
		{"deadline before ready", true, wire.DeclarationReadinessReady, "", "activating:ordered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p, s, _ := newNativeAdmitTestProvider(t, "ordered")
				ctx, cancel := context.WithTimeout(t.Context(), readyWait)
				defer cancel()
				held, release := make(chan struct{}), make(chan struct{})
				result := make(chan nativeAdmissionSample, 1)
				go func() {
					reads := 0
					ready, why := p.awaitReady(ctx, func() (*providerSupervisor, string) {
						reads++
						if reads == 2 {
							close(held)
							<-release
						}
						return s, ""
					})
					result <- nativeAdmissionSample{why, ready != nil}
				}()
				<-s.wanted
				s.set(wire.DeclarationReadinessStarting, "launched")
				<-held
				if tc.deadlineFirst {
					<-ctx.Done()
				}
				s.set(tc.readiness, tc.reason)
				<-ctx.Done()
				close(release)
				if got := <-result; got.ready || got.reason != tc.want {
					t.Fatalf("admission: %+v, want %q", got, tc.want)
				}
			})
		})
	}
}

func TestProviderAdmissionKeepsTheReadyLaunchSeparateFromItsSuccessor(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s, _ := newNativeAdmitTestProvider(t, "replaced")
		held, release := make(chan struct{}), make(chan struct{})
		result := make(chan nativeAdmissionSample, 1)
		go func() {
			reads := 0
			ready, why := p.awaitReady(t.Context(), func() (*providerSupervisor, string) {
				reads++
				if reads == 2 {
					close(held)
					<-release
				}
				return s, ""
			})
			result <- nativeAdmissionSample{why, ready != nil}
		}()
		<-s.wanted
		s.set(wire.DeclarationReadinessStarting, "launched")
		<-held
		s.set(wire.DeclarationReadinessReady, "")
		s.set(wire.DeclarationReadinessRestarting, "exited")
		s.set(wire.DeclarationReadinessStarting, "launched")
		s.set(wire.DeclarationReadinessReady, "")
		close(release)
		if got := <-result; got.ready || got.reason != "provider:closed" {
			t.Fatalf("admission carried to a different launch: %+v", got)
		}
		if ready, reason := p.awaitReady(t.Context(), func() (*providerSupervisor, string) { return s, "" }); ready != s || reason != "" {
			t.Fatalf("fresh admission to the ready successor: ready=%v reason=%q", ready != nil, reason)
		}
	})
}

func TestNativeAdmitCancellationWithdrawsOnlyTheCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, s, host := newNativeAdmitTestProvider(t, "slow")
		ctx := inference.WithAdmissionProfile(t.Context(), router.ProfileChat)
		wait, cancel := context.WithCancel(ctx)
		defer cancel()
		result := make(chan nativeAdmissionSample, 1)
		go func() {
			reason, ready := p.nativeAdmit(wait, host, "owner/fixture-model")
			result <- nativeAdmissionSample{reason, ready}
		}()
		<-s.wanted
		cancel()
		if admission := <-result; admission.ready || admission.reason != "caller" {
			t.Fatalf("cancelled admission: %+v", admission)
		}
		s.set(wire.DeclarationReadinessReady, "")
		if reason, ok := p.nativeAdmit(ctx, host, "owner/fixture-model"); !ok || reason != "" {
			t.Fatalf("admission after the first caller cancelled: ok=%v reason=%q", ok, reason)
		}
	})
}

// A host the router picked that is not a declared native provider (hosted,
// or a local product) is never gated: FAC-R8 is about a declared on-demand
// provider's own launch, not every host's readiness.
func TestNativeAdmitIgnoresNonNativeHosts(t *testing.T) {
	p, _, _ := newNativeAdmitTestProvider(t, "irrelevant")
	hosted := &router.Host{Name: "hosted-host"}
	reason, ok := p.nativeAdmit(context.Background(), hosted, "some-model")
	if !ok || reason != "" {
		t.Fatalf("hosted host: ok=%v reason=%q", ok, reason)
	}
}

// nativeInferenceHosts stays the router's supported local chat mediation
// profile, plus an on-demand declaration still starting its first launch
// (FAC-R8): the router then has a host for a pinned call to wait on. A
// declaration reached any other way must already answer to be routed at all,
// as before.
func TestNativeInferenceHostsIncludesOnDemandBeforeFirstReady(t *testing.T) {
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := &runtimeProviders{principal: principal, report: func(error) {}, supervisors: map[string]*providerSupervisor{}}
	onDemand := providerFile{Version: providerFileVersion, DeclaredBy: program,
		Declaration: providerDeclaration{Name: "ondemand", Program: program, Endpoint: "private-ondemand", Transport: transportNative,
			Contracts: []string{inference.Contract}, Models: []string{"owner/fixture-model"}, Activation: wire.ActivationOnDemand.String()}}
	attach := providerFile{Version: providerFileVersion, DeclaredBy: program,
		Declaration: providerDeclaration{Name: "attach", Program: program, Endpoint: "private-attach", Transport: transportNative,
			Contracts: []string{inference.Contract}, Models: []string{"owner/fixture-model"}, Activation: wire.ActivationAttach.String()}}
	p.supervisors["ondemand"] = newFixtureProviderSupervisor(t, p, onDemand)
	p.supervisors["attach"] = newFixtureProviderSupervisor(t, p, attach)
	// Neither has probed yet: the on-demand declaration reads idle and the
	// attach declaration reads unreachable (newProviderSupervisor's defaults).

	names := map[string]bool{}
	for _, h := range p.nativeInferenceHosts() {
		names[h.Name] = true
	}
	if !names["ondemand"] {
		t.Fatalf("an on-demand declaration must be a candidate before its first launch (FAC-R8)")
	}
	if names["attach"] {
		t.Fatalf("an attach declaration that has not answered is not yet a router candidate")
	}
}

// A chat Start onto an on-demand provider that is still launching answers
// unavailable activating:<name> while its caller still listens. The
// launch wait used to run to the caller's own five-second deadline, so the
// refusal was written after the client had hung up and OpenCode showed the
// accepted-work "may still have run" sentence for a request no host took.
func TestNativeChatStartAnswersActivatingBeforeTheCallerDeadline(t *testing.T) {
	p, s, host := newNativeAdmitTestProvider(t, "launching")
	provider, err := inference.New(inference.Config{Router: router.New(host), Admit: p.nativeAdmit,
		Decide: func(context.Context, inference.Subject, string, string) (string, error) { return "permitted", nil },
		Apply: func(context.Context, inference.Subject, string, string, string) (map[string]string, string) {
			return nil, "applied"
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { provider.Close() })
	const budget = 3 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	deadline, _ := ctx.Deadline()
	request := iwire.Request{Model: "owner/fixture-model", Messages: []iwire.Message{{Role: iwire.RoleUser,
		Parts: []iwire.Part{{Kind: iwire.PartKindText, Text: "hi"}}}}}
	got := provider.Start(ctx, nativeEmbedCaller, request)
	left := time.Until(deadline)
	if got.Outcome != iwire.StartOutcomeUnavailable || got.Reason != "activating:launching" {
		t.Fatalf("Start onto a launching provider: %s %q", got.Outcome, got.Reason)
	}
	if left < time.Second {
		t.Fatalf("refusal left %v of the caller's deadline; the caller needs time to read it", left)
	}
	if !activated(s) {
		t.Fatal("the launch was not activated")
	}
}
