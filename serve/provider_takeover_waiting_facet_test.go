package main

import (
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The takeover ends a waiting Keep of another declarer's change only when
// the waiting facet is the one that last served, field for field.
func TestWaitingKeepEndsOnlyForTheFacetThatServed(t *testing.T) {
	facet := registration.ProviderFacet{Name: "modelhost", Arguments: []string{"serve", "--endpoint", "{endpoint}"},
		Endpoint: "configured-native", Activation: registration.ActivationOnDemand, Services: []string{"abstraction.inference/chat@1"}}
	served := registration.Registration{Key: `C:\tools\modelhostd.exe`, Spec: registration.RegistrationSpec{Program: `C:\tools\modelhostd.exe`, Providers: []registration.ProviderFacet{facet}},
		Revision: "1b86f3616e4faf550b720796f41e7449e684bda9b38bb197", Epoch: "1ebce35d5a6c1058e6500e69bed442cbbd152054229791ce",
		Source: registration.SourceOperator, State: registration.StateEnabled, IdentityEvidence: registration.IdentityEvidenceProgram,
		Accepted: "2026-12-26T14:42:52.145319Z", Verification: registration.VerificationUnverified, VerificationReason: "identity:unsigned",
		Verified: "2026-12-26T14:42:52.152776Z"}
	raw, err := registrationEncoded(registration.EncodeRegistration, &served)
	if err != nil {
		t.Fatal(err)
	}
	s := &applicationV3Registrations{programApprovals: map[string]registrationProgramApproval{"k": {Served: string(raw)}}}
	c := takeover{key: "k", facet: registration.FacetReference{Kind: registration.FacetKindProvider, Name: "modelhost"}}
	same := registration.RegistrationSpec{Program: served.Spec.Program, Providers: []registration.ProviderFacet{cloneProviderFacet(facet)}}
	if !waitingKeepEnds(s, c, same) {
		t.Fatal("the facet that served did not end the waiting Keep")
	}
	widened := cloneProviderFacet(facet)
	widened.Services = append(widened.Services, "abstraction.inference/embed@1")
	if waitingKeepEnds(s, c, registration.RegistrationSpec{Program: served.Spec.Program, Providers: []registration.ProviderFacet{widened}}) {
		t.Fatal("a facet with another service ended the waiting Keep")
	}
}
