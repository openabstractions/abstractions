//go:build windows

package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"os"
	"strings"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstraction-identity/listen"
)

const registryOffersFixtureCallBudget = 10 * time.Second

func TestRegistryOffersNativeHolderAndStoredPaging(t *testing.T) {
	runtime, caller := registryObserverFixture(t)
	state := t.TempDir()
	d := registration1459Directory(t, state)
	d.owner = caller.Account
	runtime.operator.credentials.runtimeRights.applications = d
	program := testProgram(t)
	held, err := openRegistryProgramImage(t.Context(), fileid.Self, program)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	image := applicationV3Source{Program: applicationV3HeldProgram(held), FileKey: applicationV3HeldKey(held),
		Code: held.Code, Proof: held.Proof}
	image.ImageSHA256, err = oasetup.RegistryHeldImageSHA256(t.Context(), held)
	if err != nil {
		t.Fatal(err)
	}
	candidate := registry3Candidate(t, "offers-native-first")
	candidate.Key = identity.NormalizeSubjectProgram(image.Program)
	candidate.Spec.Program = candidate.Key
	first := &candidate.Spec.Providers[0]
	first.Engines = []registration.EngineFact{{ID: "fixture-engine", Name: "Fixture Engine"}}
	second := *first
	second.Name, second.Endpoint = "offers-native-second", "offers-native-second"
	candidate.Spec.Providers = append(candidate.Spec.Providers, second)
	fixturePersistKeptOfferHolder(t, d, candidate, image)
	principal, err := currentPrincipal()
	if err != nil {
		t.Fatal(err)
	}
	endpoint := listen.Endpoint(fmt.Sprintf("registry-offers-%d-%d", os.Getpid(), endpointSeq.Add(1)))
	server, err := listenRegistry(endpoint, runtime, caller.Account, func(err error) { t.Log(err) })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	frames := listen.FrameClient{Endpoint: endpoint, Timeout: registryOffersFixtureCallBudget, MaxFrame: registrationRecordFileLimit,
		Server: &listen.ServerExpectation{Principal: principal, Program: program}}
	client := registration.NewRegistryV3Client(frames.WithContext(ctx))
	page, err := client.ListOffers("")
	if err != nil || page.Outcome != registration.OutcomePage || len(page.Providers) != 0 || page.Next != "" {
		t.Fatal(page, err)
	}
	if _, _, err := readStoredProviderOffers(ctx, providerOfferPath(d.v3)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(providerOfferPath(d.v3)); !os.IsNotExist(err) {
		t.Fatal("an empty read created the offers record", err)
	}
	locator := "https://example.invalid/" + strings.Repeat("w", 570<<10)
	offer := fixtureProviderOffer("From kept native provider", locator)
	for _, name := range []string{first.Name, second.Name} {
		out, err := client.DeclareOffers(name, []registration.ModelOffer{offer})
		if err != nil || out.Outcome != registration.OutcomeApplied {
			t.Fatal(name, out, err)
		}
	}
	if out, err := client.DeclareOffers("unheld-provider", []registration.ModelOffer{offer}); err != nil || out.Outcome != registration.OutcomeForbidden {
		t.Fatal("native caller declared outside its current registration", out, err)
	}
	page, err = client.ListOffers("")
	if err != nil || page.Outcome != registration.OutcomePage || len(page.Providers) != 1 || page.Providers[0].Provider != first.Name || page.Next == "" {
		t.Fatalf("first page count %d, cursor %q, err %v", len(page.Providers), page.Next, err)
	}
	if next, err := client.ListOffers(page.Next); err != nil || len(next.Providers) != 1 || next.Providers[0].Provider != second.Name || next.Next != "" {
		t.Fatalf("second page count %d, cursor %q, err %v", len(next.Providers), next.Next, err)
	}
	if out, err := client.DeclareOffers(first.Name, []registration.ModelOffer{}); err != nil || out.Outcome != registration.OutcomeApplied {
		t.Fatal("native clear", out, err)
	}
	// A cursor from the reading before the clear is a gap with no rows and
	// no continuation (ruling AP 2).
	if gap, err := client.ListOffers(page.Next); err != nil || gap.Outcome != registration.OutcomeGap || len(gap.Providers) != 0 || gap.Next != "" {
		t.Fatal("pre-clear cursor", gap, err)
	}
	if next, err := client.ListOffers(""); err != nil || len(next.Providers) != 1 || next.Providers[0].Provider != second.Name || next.Next != "" {
		t.Fatalf("clear changed the sibling page: count %d, err %v", len(next.Providers), err)
	}
}
