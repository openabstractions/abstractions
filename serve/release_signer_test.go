package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"strings"
	"testing"
)

// Every release pair is a real key pair read from a signing certificate: a
// placeholder must never reach main.
func TestReleaseSignersAreReal(t *testing.T) {
	if len(oasetup.OaReleaseSigners) == 0 {
		t.Fatal("no OpenAbstractions release signer")
	}
	for _, pair := range oasetup.OaReleaseSigners {
		publisher, ok1 := strings.CutPrefix(pair.Publisher, "authenticode-dn-sha256:")
		issuer, ok2 := strings.CutPrefix(pair.Issuer, "authenticode-issuer-dn-sha256:")
		if !ok1 || !ok2 || !oasetup.AgentHex(publisher, 32) || !oasetup.AgentHex(issuer, 32) {
			t.Fatalf("release pair %+v is not a computed key pair", pair)
		}
	}
}
