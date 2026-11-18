package product

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
)

// The catalog's offers of each catalog engine, generated from its package's
// models.json by installer/engines/build_engine.py --panel.
//
//go:embed engine_offers_catalog.json
var engineOffersCatalogJSON []byte

var engineOffersCatalog = decodeOffersCatalog(engineOffersCatalogJSON, "offers")

// decodeOffersCatalog decodes a generated catalog of models.json documents
// by engines.tsv id.
func decodeOffersCatalog(data []byte, kind string) map[string]registration.ModelOffers {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		panic(fmt.Errorf("decode the catalog's engine %s: %w", kind, err))
	}
	catalog := make(map[string]registration.ModelOffers, len(raw))
	for id, doc := range raw {
		offers, err := registration.DecodeModelOffers(doc)
		if err != nil {
			panic(fmt.Errorf("decode the catalog's %s %s: %w", id, kind, err))
		}
		catalog[id] = *offers
	}
	return catalog
}

// CatalogEngineOffers are the offers the catalog lists for the engine
// package whose engines.tsv id is id, as the package's own models.json
// states them.
func CatalogEngineOffers(id string) []registration.ModelOffer {
	return engineOffersCatalog[id].Offers
}

// installedOffersFiles is the platform's installed-file proof. Tests replace
// it.
var installedOffersFiles = InstalledEngineOffers

// EngineOffers are the offers of the engine package whose engines.tsv id is
// id: the installed package's models.json when the platform records one,
// else the catalog's. An unreadable installed file writes a log line and the
// catalog's offers stand.
func EngineOffers(ctx context.Context, id string) []registration.ModelOffer {
	files, err := installedOffersFiles(ctx)
	if err != nil {
		log.Printf("engine offers: the installed packages' offers could not all be read: %v", err)
	}
	for _, file := range files {
		if file.Engine != id {
			continue
		}
		raw, err := os.ReadFile(file.Path)
		if err == nil {
			var offers *registration.ModelOffers
			if offers, err = registration.DecodeModelOffers(raw); err == nil {
				return offers.Offers
			}
		}
		log.Printf("engine offers: the installed %s package's offers are unreadable; the catalog's stand: %v", id, err)
	}
	return CatalogEngineOffers(id)
}

// The catalog's package manifest of each catalog engine that ships one,
// generated from its package's oa-engine.json by
// installer/engines/build_engine.py --panel.
//
//go:embed engine_packages_catalog.json
var enginePackagesCatalogJSON []byte

var enginePackagesCatalog = func() map[string]*engine.EngineManifest {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(enginePackagesCatalogJSON, &raw); err != nil {
		panic(fmt.Errorf("decode the catalog's engine packages: %w", err))
	}
	catalog := make(map[string]*engine.EngineManifest, len(raw))
	for id, doc := range raw {
		manifest, err := engine.Decode(doc)
		if err != nil {
			panic(fmt.Errorf("decode the catalog's %s package manifest: %w", id, err))
		}
		catalog[id] = manifest
	}
	return catalog
}()

// CatalogEnginePackage is the package manifest the catalog lists for the
// engine package whose engines.tsv id is id.
func CatalogEnginePackage(id string) (*engine.EngineManifest, bool) {
	m, ok := enginePackagesCatalog[id]
	return m, ok
}
