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
	saved := installedAgentGatewayKey
	t.Cleanup(func() { installedAgentGatewayKey = saved })
	installedAgentGatewayKey = func(context.Context) (string, bool, error) {
		looked++
		return "", false, errors.New("installed runtime unreadable")
	}
	d := &applicationDirectory{}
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

// An OA image without a version name, as every macOS image is, registers
// while the runtime that reads it is not the installed one, as between an
// update's install and the runtime's restart: the gateway beside the
// installed runtime decides.
func TestSharedGatewayLookupNeedsNoInstalledRuntimeMatch(t *testing.T) {
	saved := installedAgentGatewayKey
	t.Cleanup(func() { installedAgentGatewayKey = saved })
	installedAgentGatewayKey = func(context.Context) (string, bool, error) { return "gateway-key", true, nil }
	d := &applicationDirectory{agentExcluded: func(context.Context, string, string) (bool, error) {
		return false, errors.New("agent enrollment: installed runtime does not name this runtime")
	}}
	oa := ownpublisher.WindowsRelease()
	if g, r := d.sharedGatewayImage(context.Background(), "/Applications/x", "app-key", oa, identity.ProofBound); g || r {
		t.Fatalf("an OA app was refused or named the gateway: gateway=%t refused=%t", g, r)
	}
	if g, r := d.sharedGatewayImage(context.Background(), "/Applications/x", "gateway-key", oa, identity.ProofBound); !g || r {
		t.Fatalf("the installed gateway was not known: gateway=%t refused=%t", g, r)
	}
}
