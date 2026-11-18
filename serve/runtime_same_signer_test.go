package main

import (
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

func TestRuntimeLogAdmitsOnlyTheRuntimesOwnSigner(t *testing.T) {
	runtimeSelf := codeSigner{team: "ABCDE12345", identifier: "org.openabstractions.runtime"}
	own := identity.Code{Trusted: true, TeamAnchored: true, TeamID: "ABCDE12345", Product: "org.openabstractions.runtime"}
	other := own
	other.TeamID = "ZYXWV98765"
	helper := own
	helper.Product = "org.openabstractions.agent-helper"
	unanchored := own
	unanchored.TeamAnchored = false
	untrusted := own
	untrusted.Trusted = false
	for _, row := range []struct {
		name string
		code identity.Code
		own  codeSigner
		want bool
	}{
		{"own signer", own, runtimeSelf, true},
		{"another team", other, runtimeSelf, false},
		{"same team, another program", helper, runtimeSelf, false},
		{"not anchored to Apple", unanchored, runtimeSelf, false},
		{"untrusted", untrusted, runtimeSelf, false},
		{"unsigned runtime", own, codeSigner{}, false},
		{"runtime without identifier", own, codeSigner{team: "ABCDE12345"}, false},
		{"unsigned peer", identity.Code{}, codeSigner{}, false},
	} {
		if got := runtimeSameSigner(row.code, row.own); got != row.want {
			t.Errorf("%s: runtimeSameSigner = %v, want %v", row.name, got, row.want)
		}
	}
}
