package product

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	engine "github.com/openabstractions/abstraction-provider-kit/go/abstraction/provider/engine"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
)

// catalogEngine is one engine's models.json as the engine catalogue copies
// it: its offers, the identities earlier releases recorded for them, and
// the sets it runs without offering them.
type catalogEngine struct {
	PackageModels
	Sets []registration.ModelOffer
}

// engineOffersCatalog is the engine catalogue's engine_offers member by
// engines.tsv id, which installer/engines/build_engine.py --panel generates
// from each engine's own models.json. An entry that does not decode offers
// nothing, with one log line.
var engineOffersCatalog = decodeEngineOffers(modelhost.EngineCatalogJSON)

func decodeEngineOffers(data []byte) map[string]catalogEngine {
	var document struct {
		EngineOffers map[string]json.RawMessage `json:"engine_offers"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		log.Printf("engine offers: the engine catalogue: %v", err)
		return nil
	}
	catalog := make(map[string]catalogEngine, len(document.EngineOffers))
	for id, doc := range document.EngineOffers {
		models, err := DecodePackageModels(doc)
		if err != nil {
			log.Printf("engine offers: the engine catalogue's offers of %s: %v", id, err)
			continue
		}
		entry := catalogEngine{PackageModels: models}
		var members struct {
			Sets json.RawMessage `json:"sets"`
		}
		if err := json.Unmarshal(doc, &members); err == nil && len(members.Sets) > 0 {
			sets, err := registration.DecodeModelOffers([]byte(`{"offers":` + string(members.Sets) + `}`))
			if err != nil {
				log.Printf("engine offers: the engine catalogue's sets of %s: %v", id, err)
			} else {
				entry.Sets = sets.Offers
			}
		}
		catalog[id] = entry
	}
	return catalog
}

// CatalogRecordedIdentities are the identities the engine catalogue's copy
// of the engine id's models.json records, raw by offer model.
func CatalogRecordedIdentities(id string) map[string]json.RawMessage {
	return engineOffersCatalog[id].Identities
}

// CatalogEngineOffers are the offers the engine catalogue copies for the
// engine whose engines.tsv id is id. Setup reads them while no installed
// package serves that kind of model.
func CatalogEngineOffers(id string) []registration.ModelOffer {
	return engineOffersCatalog[id].Offers
}

// CatalogEngineSets are every model set the engine catalogue knows for the
// engine id: its offers, then the sets it runs without offering them. A
// recipe an earlier release hosted is checked against these.
func CatalogEngineSets(id string) []registration.ModelOffer {
	return append(append([]registration.ModelOffer(nil), CatalogEngineOffers(id)...), engineOffersCatalog[id].Sets...)
}

// EngineSets are every model set the engine id runs: its installed offers,
// then the catalogue's sets it runs without offering them.
func EngineSets(ctx context.Context, id string) []registration.ModelOffer {
	return append(append([]registration.ModelOffer(nil), EngineOffers(ctx, id)...), engineOffersCatalog[id].Sets...)
}

// installedOffersFiles is the platform's installed-file proof. Tests replace
// it.
var installedOffersFiles = InstalledEngineOffers

// EngineOffers are the offers of the installed engine id: the models.json
// its installer records, else the one in its package root <tools>/engines/<id>.
// An engine that is not installed offers nothing. An unreadable file writes
// a log line.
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
			var models PackageModels
			if models, err = DecodePackageModels(raw); err == nil {
				return models.Offers
			}
		}
		log.Printf("engine offers: the installed %s package's offers are unreadable: %v", id, err)
	}
	for _, root := range installedRoots() {
		if root.ID == id {
			return root.Models.Offers
		}
	}
	return nil
}

// InstalledPackage is one engine package root in an installation folder
// only an administrator writes: its folder name, the name and version of
// its oa-engine.json, and its models.json.
type InstalledPackage struct {
	ID, Name, Version string
	Path              string
	Models            PackageModels
}

// installedRoots is InstalledPackageRoots; tests replace it.
var installedRoots = InstalledPackageRoots

// InstalledPackageRoots are the package roots under <tools>/engines of each
// installation folder with standing (InstallFolders), on every system. A
// root without a models.json is left out; one whose files do not read is
// left out with one log line.
func InstalledPackageRoots() []InstalledPackage {
	var out []InstalledPackage
	for _, tools := range InstallFolders() {
		out = append(out, PackageRootsIn(filepath.Join(tools, "engines"))...)
	}
	return out
}

// PackageRootsIn reads the package roots directly under folder.
func PackageRootsIn(folder string) []InstalledPackage {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil
	}
	var out []InstalledPackage
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		root := filepath.Join(folder, entry.Name())
		path := filepath.Join(root, "models.json")
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		pkg, err := readPackageRoot(root, raw)
		if err != nil {
			log.Printf("engine offers: the package root %s offers nothing: %v", root, err)
			continue
		}
		pkg.ID, pkg.Path = entry.Name(), path
		out = append(out, pkg)
	}
	return out
}

func readPackageRoot(root string, raw []byte) (InstalledPackage, error) {
	models, err := DecodePackageModels(raw)
	if err != nil {
		return InstalledPackage{}, err
	}
	manifest, err := os.ReadFile(filepath.Join(root, "oa-engine.json"))
	if err != nil {
		return InstalledPackage{}, err
	}
	var facts struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(manifest, &facts); err != nil {
		return InstalledPackage{}, fmt.Errorf("oa-engine.json: %w", err)
	}
	return InstalledPackage{Name: facts.Name, Version: facts.Version, Models: models}, nil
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

// SetupOffers are the offers Setup shows for the engine id: the installed
// package's own, else the engine catalogue's copy while no installed
// package serves them.
func SetupOffers(ctx context.Context, id string) []registration.ModelOffer {
	if offers := EngineOffers(ctx, id); len(offers) != 0 {
		return offers
	}
	return CatalogEngineOffers(id)
}
