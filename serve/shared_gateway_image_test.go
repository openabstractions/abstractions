package main

import (
	"context"
	"errors"
	"testing"

	"github.com/openabstractions/abstraction-facade/go-core/ownpublisher"
	identity "github.com/openabstractions/abstraction-identity"
)

// OA's shared gateway is known by its certificate and signed
// OriginalFilename. A failed installed-gateway lookup refuses only an OA
// image without that name; every other image registers without it.
func TestSharedGatewayIsKnownByItsCertificate(t *testing.T) {
	var looked int
	d := &applicationDirectory{agentExcluded: func(context.Context, string, string) (bool, error) {
		looked++
		return false, errors.New("installed runtime unreadable")
	}}
	ctx := context.Background()
	oa := ownpublisher.WindowsRelease()
	gateway := oa
	gateway.OriginalName = "openabstractions-mcp.exe"
	other := identity.Code{Trusted: true, Organization: "Vendor", CommonName: "Vendor", Country: "US", OriginalName: "openabstractions-mcp.exe"}
	for _, c := range []struct {
		name             string
		code             identity.Code
		proof            identity.Proof
		gateway, refused bool
	}{
		{"oa gateway", gateway, identity.ProofBound, true, false},
		{"another vendor's image of the same name", other, identity.ProofBound, false, false},
		{"unsigned", identity.Code{}, identity.ProofUnsigned, false, false},
		{"oa image without a version name", oa, identity.ProofBound, false, true},
	} {
		g, r := d.sharedGatewayImage(ctx, `C:\Apps\x.exe`, "key", c.code, c.proof)
		if g != c.gateway || r != c.refused {
			t.Errorf("%s: gateway=%t refused=%t", c.name, g, r)
		}
	}
	if looked != 1 {
		t.Fatalf("the installed gateway lookup ran %d times, want only for the unnamed OA image", looked)
	}
}
