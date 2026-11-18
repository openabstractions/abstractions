package main

import (
	"slices"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// A package root whose program carries no signature, in a folder the
// person's programs write, registers waiting for the person's Keep in the
// Panel; it serves nothing before.
func TestAnUnsignedPackageInThePersonsFolderWaitsForTheirKeep(t *testing.T) {
	p, d, self := registry3LegacyFixture(t)
	tools, _ := packageFixture(t, p)
	placePackage(t, tools, "acme", self, packageDeclaration("acme-chat", "acme-provider.exe"))
	if err := p.adoptAtStartup(t.Context()); err != nil {
		t.Fatal(err)
	}
	facet := registration.FacetReference{Kind: registration.FacetKindProvider, Name: "acme-chat"}
	rows, _, _, _, _, err := d.programRegistrations(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rows, func(row registration.Registration) bool { return registrationHasFacet(row.Spec, facet) })
	if i < 0 {
		t.Fatal("the unsigned package did not register")
	}
	if rows[i].State != registration.StatePendingApproval {
		t.Fatalf("the unsigned package registered without the person's Keep: %+v", rows[i])
	}
	installed := p.installedDeclarations(nil)
	if j := slices.IndexFunc(installed, func(f providerFile) bool { return f.Declaration.Name == "acme-chat" }); j >= 0 && p.shippedProvider(installed[j]) {
		t.Fatal("the unsigned package has product standing")
	}
}
