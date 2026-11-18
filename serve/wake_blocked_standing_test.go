package main

import (
	"testing"

	msg "github.com/openabstractions/abstraction-facade/go/abstraction/facade/messages"
	identity "github.com/openabstractions/abstraction-identity"
)

// A signed helper's image read again says which standing it lost: no trusted
// signature, or another signer by subject, issuer or team.
func TestSignedStandingLostNamesTheCause(t *testing.T) {
	kept := identity.Code{Subject: "OpenAbstractions", Issuer: "CA", TeamID: "T"}
	for _, c := range []struct {
		name   string
		signed bool
		held   identity.Code
		want   msg.WakeBlocked
	}{
		{"same signer", true, kept, ""},
		{"unsigned", false, identity.Code{}, msg.WakeBlockedHelperUnsigned},
		{"other subject", true, identity.Code{Subject: "Other", Issuer: "CA", TeamID: "T"}, msg.WakeBlockedHelperOtherPublisher},
		{"other issuer", true, identity.Code{Subject: "OpenAbstractions", Issuer: "Other CA", TeamID: "T"}, msg.WakeBlockedHelperOtherPublisher},
	} {
		if got := signedStandingLost(c.signed, c.held, kept); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
