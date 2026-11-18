//go:build windows

package main

import (
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-identity/fileid"
	inference "github.com/openabstractions/abstraction-inference/go"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
)

// What the person removed from an installed package changes only by the
// person's command, the Panel or Setup. Another program's edit of the
// package's hosted models leaves the record as it was.
func TestOnlyThePersonsProgramsChangeTheRemovals(t *testing.T) {
	k, key, _ := takenOverPackage(t)
	row, ok := programRegistrationNow(k.run.d, key)
	if !ok {
		t.Fatal("no package record")
	}
	spec, err := cloneRegistrationSpec(row.Spec)
	if err != nil {
		t.Fatal(err)
	}
	facet := cloneProviderFacet(spec.Providers[0])
	hosted := packageFacetHosted(facet)
	if len(hosted) == 0 {
		t.Fatal("the package hosts nothing to remove")
	}
	unhostObjectFromFacet(&facet, hosted[0].Store, hosted[0].Object)
	spec.Providers[0] = facet
	other := filepath.Join(t.TempDir(), "other.exe")
	rights := k.registry.operator.credentials.runtimeRights
	if err := rights.policy.Set(rwire.Subject{Account: rights.owner, Program: other}, ActionProviderManage, "account", true); err != nil {
		t.Fatal(err)
	}
	out := k.registry.registerProgram(t.Context(), inference.Subject{Account: k.caller.Account, Program: other}, row.Revision, false, *spec, fileid.Self)
	if out.Outcome == registration.OutcomeApplied {
		t.Fatalf("another program edited the installed package: %+v", out)
	}
	removed, _, err := k.registry.providers.modelHostRemovals()
	if err != nil || len(removed) != 0 {
		t.Fatalf("another program's edit recorded removals %v (%v)", removed, err)
	}
}
