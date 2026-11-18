package product

import (
	"context"
	_ "embed"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// The model sets each catalog engine runs without offering them, generated
// from the model_sets.json beside its package's models.json by
// installer/engines/build_engine.py --panel.
//
//go:embed engine_sets_catalog.json
var engineSetsCatalogJSON []byte

var engineSetsCatalog = decodeOffersCatalog(engineSetsCatalogJSON, "sets")

// CatalogEngineSets are every model set the catalog knows for the engine
// package whose engines.tsv id is id: its offers, then the sets it runs
// without offering them. Keep pins and recipes read these; pages that list
// offers read CatalogEngineOffers.
func CatalogEngineSets(id string) []registration.ModelOffer {
	return append(append([]registration.ModelOffer(nil), CatalogEngineOffers(id)...), engineSetsCatalog[id].Offers...)
}

// EngineSets are every model set the engine package whose engines.tsv id is
// id runs: its offers as EngineOffers reads them, then the catalog's sets it
// runs without offering them.
func EngineSets(ctx context.Context, id string) []registration.ModelOffer {
	return append(append([]registration.ModelOffer(nil), EngineOffers(ctx, id)...), engineSetsCatalog[id].Offers...)
}
