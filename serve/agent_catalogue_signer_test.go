package main

import (
	"testing"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/integrations"
)

// A catalogue entry that asks to self-register with a signer other than the
// OA release signer registers only through the operator path, and only one entry self-registers.
func TestCatalogueSelfRegistrationNeedsTheReleaseSigner(t *testing.T) {
	images := map[string]string{"windows": "x.exe", "darwin": "x", "linux": "x"}
	foreign := integrations.Integration{Name: "foreign", Title: "Foreign", SelfRegisters: true, HelperImages: images,
		Signer: "authenticode-dn-sha256:" + "00000000000000000000000000000000000000000000000000000000000000ff"}
	if got := selfRegisteringIntegration([]integrations.Integration{foreign}); got != "" {
		t.Fatalf("foreign signer self-registers as %q", got)
	}
	first := integrations.Integration{Name: "first", Title: "First", SelfRegisters: true, Signer: integrations.ReleaseSigner, HelperImages: images}
	second := first
	second.Name = "second"
	if got := selfRegisteringIntegration([]integrations.Integration{foreign, first, second}); got != "first" {
		t.Fatalf("self-registering entry = %q, want first", got)
	}
	if got := selfRegisteringIntegration(integrations.All()); got != "opencode" || catalogueHostParty != "opencode" {
		t.Fatalf("shipped catalogue self-registers %q (%q), want opencode", got, catalogueHostParty)
	}
	for _, r := range rosterDeclarations() {
		if r.signedSelf != (r.name == "opencode") {
			t.Fatalf("%s signedSelf = %v", r.name, r.signedSelf)
		}
		if !rosterDeclarationName(r.name) || !connectorEntryName(r.connector) {
			t.Fatalf("%s/%s is not protected", r.name, r.connector)
		}
	}
	if rosterDeclarationName("example") || connectorEntryName("oa-example-integration") {
		t.Fatal("a name outside the catalogue is protected")
	}
}

// A catalogue name stays protected on a system where its entry ships no
// helper image, and that entry never self-registers there.
func TestCatalogueNameWithoutHelperHereStaysProtected(t *testing.T) {
	elsewhere := map[string]string{"plan9": "oa-elsewhere-integration"}
	entries := []integrations.Integration{{Name: catalogueHostParty, Title: "Elsewhere", Signer: integrations.ReleaseSigner, SelfRegisters: true, HelperImages: elsewhere}}
	roster := rosterDeclarationsOf(entries)
	if len(roster) != 1 || roster[0].name != catalogueHostParty || roster[0].connector != "" || roster[0].signedSelf {
		t.Fatalf("roster = %+v, want the name protected with no connector and no self-registration", roster)
	}
}
