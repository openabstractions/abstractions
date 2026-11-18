package main

import (
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	inference "github.com/openabstractions/abstraction-inference/go"
)

// A saved registration whose local-host chat request carries no purpose stays
// indexed across a start where the host's managed standing is not published
// yet; a new registration still needs the purpose.
func TestSavedChatRequestStaysIndexedBeforeHostStanding(t *testing.T) {
	g := starterRegistrationGateway(t)
	request := starterRequest(inference.ActionComplete, `"`+inference.ResourceHost("modelhost")+`"`)
	request.Purpose = ""
	m := starterManifest(request)
	raw := registration.EncodeManifest(m)
	if _, err := g.parseManifest(raw, "", nil, true); err != nil {
		t.Fatalf("the saved registration left the index: %v", err)
	}
	if _, err := g.parseManifest(raw, "", nil, false); err == nil {
		t.Fatal("a new registration's chat request was admitted without a purpose")
	}
}
