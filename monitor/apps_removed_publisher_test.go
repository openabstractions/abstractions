package main

import (
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
	identity "github.com/openabstractions/abstraction-identity"
)

// TestAnotherProductOfARemovedAppsPublisherSaysSo reads the runtime's rows for
// a removed signed app and a second product of its publisher waiting to be
// turned on. The second row names the publisher and the removed app; an app of
// another publisher is not marked.
func TestAnotherProductOfARemovedAppsPublisherSaysSo(t *testing.T) {
	subject := func(signer, product string) string {
		s, ok := identity.Publisher{CommonName: signer, Product: product, OriginalName: product + ".exe"}.Subject()
		if !ok {
			t.Fatalf("no subject for %s %s", signer, product)
		}
		return s
	}
	states := []applications.ApplicationConnection{
		{Application: "comfyui", Title: "ComfyUI", State: applications.ConnectionStateTurnedOff, Publisher: subject("Example Ltd", "ComfyUI")},
		{Application: "comfy-studio", Title: "Comfy Studio", State: applications.ConnectionStateNotTurnedOn, Publisher: subject("Example Ltd", "Studio")},
		{Application: "other", Title: "Other", State: applications.ConnectionStateNotTurnedOn, Publisher: subject("Someone Else", "Other")},
	}
	rows := []appsRow{{Application: "comfyui"}, {Application: "comfy-studio"}, {Application: "other"}}
	removedPublisherNotes(states, rows)
	if rows[1].Note != "From Example Ltd, whose ComfyUI you removed." || rows[0].Note != "" || rows[2].Note != "" {
		t.Fatalf("notes: %+v", rows)
	}
}
