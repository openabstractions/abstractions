package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// An installed package's models.json that names a credential in a source
// shows no row for that offer and never reaches Download with it; its other
// offers show.
func TestInstalledPackageOfferNamingCredentialIsLeftOut(t *testing.T) {
	named := fixtureProviderOffer("Named", "https://gated.example/w.gguf")
	named.Model = "named-model"
	named.Files[0].Sources[0].Credential = "hub"
	open := fixtureProviderOffer("Open", "https://open.example/x.gguf")
	path := filepath.Join(t.TempDir(), "models.json")
	list := registration.ModelOffers{Offers: []registration.ModelOffer{named, open}}
	if err := os.WriteFile(path, registration.EncodeModelOffers(&list), 0o600); err != nil {
		t.Fatal(err)
	}
	saved := installedEngineOffers
	installedEngineOffers = func(context.Context) ([]product.EngineOffersFile, error) {
		return []product.EngineOffersFile{{Engine: "pytorch", Product: "{11111111-2222-3333-4444-555555555555}", Path: path}}, nil
	}
	t.Cleanup(func() { installedEngineOffers = saved })

	read := readInstalledPackageOffers(t.Context())
	if len(read) != 1 || len(read[0].offers) != 1 || read[0].offers[0].Model != open.Model {
		t.Fatalf("installed offers read: %+v", read)
	}
	encoded, err := registrationEncoded(registration.EncodeModelOffer, &named)
	if err != nil {
		t.Fatal(err)
	}
	files, err := plannedOfferSubmissions(modelOfferPlan{encoded: string(encoded)}, &named, nil)
	if err != nil || files != nil {
		t.Fatalf("an offer naming a credential reached Download as %d files: %v", len(files), err)
	}
}
