package main

import (
	"slices"
	"testing"

	cwire "github.com/openabstractions/abstraction-credentials/go/abstraction/credentials/api"
	request "github.com/openabstractions/abstraction-download/go/abstraction/download/request"
	downloadserve "github.com/openabstractions/abstraction-download/go/serve"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	job "github.com/openabstractions/abstraction-job/go/abstraction/job/acceptance"
)

// A Download of an offer adds, after each open source, a source carrying the
// asking account's one saved credential whose hosts cover the source's host,
// and requires credentials@2 for that file only. Two credentials for one
// host add none; another account's credentials are never read. A
// credential saved for a host without a port rides the https port alone.
func TestOfferDownloadAddsTheOneCoveringCredential(t *testing.T) {
	offer := fixtureProviderOffer("Gated", "https://gated.example/w.gguf")
	open := fixtureProviderOffer("", "https://open.example/x.gguf").Files[0]
	open.Name = "open.gguf"
	offer.Files = append(offer.Files, open)
	encoded, err := registrationEncoded(registration.EncodeModelOffer, &offer)
	if err != nil {
		t.Fatal(err)
	}
	plan := modelOfferPlan{encoded: string(encoded)}
	saved := map[string][]cwire.Metadata{"person": {
		{Name: "hub", State: cwire.StateActive, Scope: cwire.Scope{Targets: []string{"Gated.Example."}, Consumers: []string{downloadserve.CredentialConsumer}}},
		{Name: "other-use", State: cwire.StateActive, Scope: cwire.Scope{Targets: []string{"gated.example"}, Consumers: []string{"abstraction.inference/remote@1"}}},
		{Name: "old", State: cwire.StateRevoked, Scope: cwire.Scope{Targets: []string{"gated.example"}, Consumers: []string{downloadserve.CredentialConsumer}}},
	}}
	var asked []string
	list := offerCredentialLister(func(account string) ([]cwire.Metadata, error) {
		asked = append(asked, account)
		return saved[account], nil
	})
	d := &applicationDirectory{}
	d.offerCredentials.Store(&list)

	files, err := plannedOfferSubmissions(plan, &offer, d.offerCredentialFor("person"))
	if err != nil || len(files) != 2 {
		t.Fatalf("submissions %d: %v", len(files), err)
	}
	gated, err := request.Decode(files[0].Spec)
	if err != nil {
		t.Fatal(err)
	}
	want := []request.Source{{Scheme: "https", Locator: "https://gated.example/w.gguf"}, {Scheme: "https", Locator: "https://gated.example/w.gguf", Credential: "hub"}}
	if !slices.Equal(gated.Sources, want) || !slices.Contains(files[0].RequiredGuarantees, request.ScopedCredentialGuarantees[0]) {
		t.Fatalf("gated file: %+v %q", gated.Sources, files[0].RequiredGuarantees)
	}
	plain, err := request.Decode(files[1].Spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Sources) != 1 || plain.Sources[0].Credential != "" || !slices.Equal(files[1].RequiredGuarantees, job.AdmissionGuarantees) {
		t.Fatalf("open file: %+v %q", plain.Sources, files[1].RequiredGuarantees)
	}
	if !slices.Equal(asked, []string{"person"}) {
		t.Fatalf("accounts read: %q", asked)
	}
	if name := d.offerCredentialFor("person")("https://gated.example:8443/w.gguf"); name != "" {
		t.Fatalf("a credential saved without a port rides port 8443: %q", name)
	}

	saved["person"] = append(saved["person"], cwire.Metadata{Name: "hub-2", State: cwire.StateActive,
		Scope: cwire.Scope{Targets: []string{"gated.example"}, Consumers: []string{downloadserve.CredentialConsumer}}})
	files, err = plannedOfferSubmissions(plan, &offer, d.offerCredentialFor("person"))
	if err != nil || len(files) != 2 {
		t.Fatalf("submissions %d: %v", len(files), err)
	}
	if two, _ := request.Decode(files[0].Spec); len(two.Sources) != 1 {
		t.Fatalf("two credentials for one host added %+v", two.Sources)
	}
}
