//go:build windows

package main

import (
	"context"
	"maps"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
)

// facetTurnOffRun is a registered provider program served through the
// native registry, with the test program standing in for the Panel.
type facetTurnOffRun struct {
	d       *applicationDirectory
	p       *runtimeProviders
	program string
	facet   registration.FacetReference
	current *registration.RegistryV3Client
}

func newFacetTurnOffRun(t *testing.T, register func(facetTurnOffRun)) facetTurnOffRun {
	t.Helper()
	p, d, program := registry3LegacyFixture(t)
	t.Cleanup(func() { p.Close() })
	rights := testRights(t, t.TempDir())
	rights.operators = []string{program}
	if err := rights.install([]string{ActionProviderManage, ActionApplicationManage}, []installationRule{
		{ActionProviderManage, "account"}, {ActionApplicationManage, "account"},
	}); err != nil {
		t.Fatal(err)
	}
	held, err := openPanelImage(t.Context(), fileid.Self, program, fileid.RefuseLinks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { held.Close() })
	rights.panels = panelRoster{images: []fileid.Handle{held}, imagePaths: []string{program}}
	rights.applications = d
	d.owner = rights.owner
	d.operator = rights.isOperator
	d.connectPeer = func(ctx context.Context, peer *identity.Peer) bool { return rights.isPanelPeer(ctx, peer) }
	endpoint := shortMediationEndpoint(t)
	operator := &inferenceOperator{credentials: &runtimeCredentials{runtimeRights: rights}, providers: p}
	host, err := listenRegistry(endpoint, &runtimeRegistry{providers: p, operator: operator}, rights.owner, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := runtimeTestContext(t, t.Context())
	done := make(chan error, 1)
	go func() { done <- host.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	transport := (listen.FrameClient{Endpoint: endpoint, Timeout: time.Duration(runtimeTestBudgetMillis(t, time.Hour)) * time.Millisecond, MaxFrame: 1 << 20}).WithContext(ctx)
	run := facetTurnOffRun{d: d, p: p, program: program, facet: registration.FacetReference{Kind: registration.FacetKindProvider, Name: "picture-engine"},
		current: registration.NewRegistryV3Client(transport)}
	if register == nil {
		registry3WriteLegacy(t, p.dir, registry3LegacyFile("picture-engine", program))
		if err := p.adoptProgramRegistrations(ctx); err != nil {
			t.Fatal(err)
		}
	} else {
		register(run)
	}
	return run
}

// publishProviders registers the run's program with one provider facet per
// name, each declaring its config keys, as an Allow of the program leaves it.
func (run facetTurnOffRun) publishProviders(t *testing.T, keys map[string][]string, names ...string) {
	t.Helper()
	candidate := registry3Candidate(t, names[0])
	candidate.Key, candidate.Spec.Program = run.program, run.program
	template := candidate.Spec.Providers[0]
	candidate.Spec.Providers = nil
	for _, name := range names {
		facet := template
		facet.Name, facet.Endpoint, facet.ConfigKeys = name, name, keys[name]
		candidate.Spec.Providers = append(candidate.Spec.Providers, facet)
	}
	source := applicationV3Source{Program: run.program, FileKey: identity.ProgramKey(run.program),
		Code: identity.Code{Trusted: true, Subject: "synthetic test provenance"}, Proof: identity.ProofBound}
	if out := run.d.publishProgramRegistration(t.Context(), "", true, candidate, &source, "operator"); out.Outcome != registration.OutcomeApplied {
		t.Fatal("publish", out)
	}
}

// keptConfig is the set of installation config reads the program's facets
// that are on still hold.
func (run facetTurnOffRun) keptConfig(t *testing.T) map[string]bool {
	t.Helper()
	custody, err := run.d.readProviderConfigCustody(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for rule := range custody.keep {
		out[rule.Resource] = true
	}
	return out
}

func (run facetTurnOffRun) set(t *testing.T, enabled bool) {
	t.Helper()
	registered := providerTurnOnRecord(t, run.d, run.facet)
	if out, err := run.current.SetEnabled(registered.Revision, run.facet, enabled); err != nil || out.Outcome != registration.OutcomeApplied {
		t.Fatal("SetEnabled", enabled, out, err)
	}
}

func (run facetTurnOffRun) facets(t *testing.T) []facetTurnOff {
	t.Helper()
	all, err := run.d.v3.readRemovals(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return all.Facets
}

// The person's Turn off of a provider records the facet, and the program's
// calls are answered turned off with no question.
func TestTurnedOffProgramIsAnsweredTurnedOffWithNoQuestion(t *testing.T) {
	run := newFacetTurnOffRun(t, nil)
	if _, off := run.d.turnedOffProgram(t.Context(), run.program); off {
		t.Fatal("a provider that is on was silenced")
	}
	run.set(t, false)
	if f := run.facets(t); len(f) != 1 || f[0].Facet != run.facet.Name {
		t.Fatalf("facet records %+v", f)
	}
	if _, off := run.d.turnedOffProgram(t.Context(), run.program); !off {
		t.Fatal("a turned-off provider's program keeps asking")
	}
}

// Turn on removes the facet's record, enables the registration, and the
// program asks again as any program that is on.
func TestTurnOnGivesTheProviderItsGrantsBack(t *testing.T) {
	run := newFacetTurnOffRun(t, nil)
	run.set(t, false)
	run.set(t, true)
	if f := run.facets(t); len(f) != 0 {
		t.Fatalf("Turn on left the facet record %+v", f)
	}
	if record := providerTurnOnRecord(t, run.d, run.facet); record.State != registration.StateEnabled {
		t.Fatalf("Turn on left the registration %v", record.State)
	}
	if _, off := run.d.turnedOffProgram(t.Context(), run.program); off {
		t.Fatal("a provider turned on again stays silenced")
	}
}

// A facet record is no app removal: the create check finds no record for an
// app of the same program.
func TestFacetRecordIsNoAppRemoval(t *testing.T) {
	run := newFacetTurnOffRun(t, nil)
	run.set(t, false)
	all, err := run.d.v3.readRemovals(t.Context())
	if err != nil || len(all.Removals) != 0 || len(all.Facets) != 1 {
		t.Fatalf("records %+v %v", all, err)
	}
	f := applicationV3ManifestFile{Source: applicationV3Source{Program: run.program, FileKey: all.Facets[0].FileKey}, Image: all.Facets[0].Image}
	if r, found := removalMatch(all, "app-of-the-engine", f); found {
		t.Fatalf("an app of the program matched %+v", r)
	}
}

// The person's Turn off of a provider takes back the config reads its Allow
// granted, and Turn on gives exactly those back.
func TestTurnedOffProviderLosesWhatItsAllowGranted(t *testing.T) {
	var run facetTurnOffRun
	run = newFacetTurnOffRun(t, func(r facetTurnOffRun) {
		r.publishProviders(t, map[string][]string{"picture-engine": {"picture.size"}}, "picture-engine")
	})
	if got := run.keptConfig(t); !maps.Equal(got, map[string]bool{"picture.size": true}) {
		t.Fatalf("the Allow holds %v", got)
	}
	run.set(t, false)
	if got := run.keptConfig(t); len(got) != 0 {
		t.Fatalf("Turn off kept %v", got)
	}
	run.set(t, true)
	if got := run.keptConfig(t); !maps.Equal(got, map[string]bool{"picture.size": true}) {
		t.Fatalf("Turn on gave back %v", got)
	}
}

// Two providers in one program: Turn off covers every provider of the
// registration, as SetEnabled does. A read both facets declared leaves, the
// program is silenced, and Turn on gives back both facets' reads and drops
// both records.
func TestTurningOffOneFacetKeepsTheOtherFacetsPermits(t *testing.T) {
	both := map[string]bool{"picture.size": true, "shared.key": true}
	run := newFacetTurnOffRun(t, func(r facetTurnOffRun) {
		r.publishProviders(t, map[string][]string{"picture-engine": {"picture.size", "shared.key"}, "chat-engine": {"shared.key"}}, "picture-engine", "chat-engine")
	})
	run.set(t, false)
	if got := run.keptConfig(t); len(got) != 0 {
		t.Fatalf("after Turn off the program holds %v", got)
	}
	if f := run.facets(t); len(f) != 2 {
		t.Fatalf("facet records %+v", f)
	}
	if _, off := run.d.turnedOffProgram(t.Context(), run.program); !off {
		t.Fatal("a program whose every provider is off keeps asking")
	}
	run.set(t, true)
	if got := run.keptConfig(t); !maps.Equal(got, both) {
		t.Fatalf("Turn on gave back %v", got)
	}
	if f := run.facets(t); len(f) != 0 {
		t.Fatalf("Turn on left facet records %+v", f)
	}
}

// A self-registered program that registers again after the person turned
// its provider off stays off, keeps its record and is answered turned off.
func TestTurnedOffSelfRegisteredProgramAsksNothingOnReregistration(t *testing.T) {
	run := newFacetTurnOffRun(t, nil)
	run.set(t, false)
	again := registry3LegacyFile("picture-engine", run.program)
	again.Declaration.Models = []string{"chat:model", "chat:other-model"}
	registry3WriteLegacy(t, run.p.dir, again)
	if err := run.p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if record := providerTurnOnRecord(t, run.d, run.facet); record.State != registration.StateDisabled {
		t.Fatalf("registering again left the registration %v", record.State)
	}
	if f := run.facets(t); len(f) != 1 {
		t.Fatalf("registering again left facet records %+v", f)
	}
	if _, off := run.d.turnedOffProgram(t.Context(), run.program); !off {
		t.Fatal("a program registering again after Turn off asks again")
	}
}

// A Turn off whose record cannot be written turns the provider on again and
// answers unavailable; registering again finds the provider on, not
// silenced and not asked about.
func TestUnrecordedTurnOffTurnsTheProviderOnAgain(t *testing.T) {
	run := newFacetTurnOffRun(t, nil)
	if err := run.d.v3.editRemovals(t.Context(), func(all *applicationRemovals) error {
		for len(all.Facets) < applicationRemovalsBound {
			all.Facets = append(all.Facets, facetTurnOff{Facet: "other", Registration: "other", Program: "other"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	registered := providerTurnOnRecord(t, run.d, run.facet)
	out, err := run.current.SetEnabled(registered.Revision, run.facet, false)
	if err != nil || out.Outcome != registration.OutcomeUnavailable {
		t.Fatal("Turn off", out, err)
	}
	if record := providerTurnOnRecord(t, run.d, run.facet); record.State != registration.StateEnabled {
		t.Fatalf("an unrecorded Turn off left the registration %v", record.State)
	}
	registry3WriteLegacy(t, run.p.dir, registry3LegacyFile("picture-engine", run.program))
	if err := run.p.adoptProgramRegistrations(t.Context()); err != nil {
		t.Fatal(err)
	}
	if record := providerTurnOnRecord(t, run.d, run.facet); record.State != registration.StateEnabled {
		t.Fatalf("registering again left the registration %v", record.State)
	}
	if _, off := run.d.turnedOffProgram(t.Context(), run.program); off {
		t.Fatal("a provider turned on again is silenced")
	}
}
