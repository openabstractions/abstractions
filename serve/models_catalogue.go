package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	registrywire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	modelhost "github.com/openabstractions/abstraction-provider-modelhost/go/reviewed"
	"github.com/openabstractions/abstractions/mcp-gateway/product"

	modelwire "github.com/openabstractions/abstraction-model/go/abstraction/model/api"
	modelservice "github.com/openabstractions/abstraction-model/go/service"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// chatCatalogue is the model catalogue of the installed package whose
// default_for names chat: the models.json its installer records, or that its
// package root in the installation's engines folder holds, else the engine
// catalogue's copy of its offers. p may be nil, for a command without the
// runtime's providers; then installer records alone count.
func chatCatalogue(ctx context.Context, p *runtimeProviders) modelservice.Catalogue {
	name, _, _, ok := modelhost.DefaultPackage("chat")
	if !ok {
		return modelhost.ModalityCatalogue("chat", "", nil)
	}
	rows := readInstalledPackageOffers(ctx)
	if p != nil {
		rows = append(rows, p.packageRootOffers()...)
	}
	var offers []registration.ModelOffer
	version := ""
	seen := map[string]bool{}
	for _, row := range rows {
		pkg, v := installedPackageIdentity(row.file)
		if pkg != name || v == "" {
			continue
		}
		version = v
		for _, offer := range row.offers {
			if !seen[offer.Model] {
				seen[offer.Model] = true
				offers = append(offers, offer)
			}
		}
	}
	return modelhost.ModalityCatalogue("chat", version, offers)
}

// installedPackageIdentity is the name and version of the package whose
// models.json file is: a package root's oa-engine.json beside it, or the
// manifest the catalogue lists for an installer's engines.tsv id. Empty when
// neither reads.
func installedPackageIdentity(file product.EngineOffersFile) (string, string) {
	if !strings.HasPrefix(file.Product, packageOffersProduct) {
		if m, ok := product.CatalogEnginePackage(file.Engine); ok {
			return m.Name, m.Version
		}
		return "", ""
	}
	raw, err := readInstalledOffersFile(filepath.Join(filepath.Dir(file.Path), "oa-engine.json"))
	if err != nil {
		log.Printf("model catalogue: the package beside %s names no version: %v", file.Path, err)
		return "", ""
	}
	var manifest struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		log.Printf("model catalogue: the package beside %s names no version: %v", file.Path, err)
		return "", ""
	}
	return manifest.Name, manifest.Version
}

// chatCatalogueRead is chatCatalogue as catalog@1 Fit's catalogue read.
func chatCatalogueRead(p *runtimeProviders) func(context.Context) (modelservice.Catalogue, error) {
	return func(ctx context.Context) (modelservice.Catalogue, error) { return chatCatalogue(ctx, p), nil }
}

// codeCatalogue is the chat package's catalogue entries for code. Fit's
// entries carry the offers' numbers even when this zero pool fits none; no
// store, model file, registry or resource service is read here.
func codeCatalogue(ctx context.Context, p *runtimeProviders) []modelwire.FitEntry {
	result := chatCatalogue(ctx, p).Fit(ctx, modelwire.CatalogUseCode, modelservice.CatalogSources{
		Pool:   func(context.Context) (int64, error) { return 0, nil },
		Served: func(context.Context, string) ([]modelservice.ServedFamily, error) { return nil, nil },
	})
	return result.Entries
}

// catalogueContent pins digest, which must name exactly one reviewed coding
// catalogue entry and, when the model catalogue states the object's own
// hashed digest (held), equal it. The pin carries the entry's size.
func catalogueContent(ctx context.Context, p *runtimeProviders, digest, held string) (string, error) {
	matches := 0
	var size int64
	for _, entry := range codeCatalogue(ctx, p) {
		if entry.Digest == digest {
			matches++
			size = entry.DownloadBytes
		}
	}
	if matches != 1 || held != "" && held != digest {
		return "", errors.New("--content digest must name one reviewed coding catalogue entry and the object's own content")
	}
	return digest + ":" + strconv.FormatInt(size, 10), nil
}

// catalogueModel identifies a singleton weights object only from its live
// hashed inventory evidence. A named digest or digest-looking filename is an
// unverified claim and supplies no catalogue identity.
func catalogueModel(m content.Manifest, entries []modelwire.FitEntry) (modelwire.FitEntry, bool) {
	if m.Kind != modelDescriptor || m.SupersededBy != "" || len(m.Entries) != 1 {
		return modelwire.FitEntry{}, false
	}
	e := m.Entries[0]
	if e.Role != "weights" && e.Role != "" || e.Evidence != content.EvidenceHashed {
		return modelwire.FitEntry{}, false
	}
	var result modelwire.FitEntry
	found := false
	for _, entry := range entries {
		if entry.Digest != e.Digest || entry.DownloadBytes != e.Size {
			continue
		}
		if found && result.Family != entry.Family {
			return modelwire.FitEntry{}, false
		}
		result, found = entry, true
	}
	return result, found
}

// catalogueInventory changes the runtime's projection alone. Source object
// IDs, bytes, registrations, policy rules and the existing hosted aliases stay
// intact. The configured alias is joined by exact store/object association.
func catalogueInventory(composed storageservice.ComposedInventory, hosted []hostedModel, entries []modelwire.FitEntry) storageservice.ComposedInventory {
	current := map[string]bool{}
	for _, store := range composed.Stores {
		current[store.Name] = store.Placement == content.PlacementLocal && store.Present && store.Domain == "" && len(store.Errors) == 0
	}
	composed.Manifests = slices.Clone(composed.Manifests)
	for i := range composed.Manifests {
		m := &composed.Manifests[i].Manifest
		if !current[m.Store] {
			continue
		}
		entry, ok := catalogueModel(*m, entries)
		if !ok {
			continue
		}
		m.Descriptor = maps.Clone(m.Descriptor)
		if m.Descriptor == nil {
			m.Descriptor = map[string]string{}
		}
		m.Descriptor["family"] = entry.Family
		m.Names = slices.Clone(m.Names)
		for _, alias := range hosted {
			if alias.Store == m.Store && alias.Object == m.ID && alias.Name != "" && !slices.ContainsFunc(m.Names, func(n content.Name) bool { return n.Name == alias.Name }) {
				m.Names = append(m.Names, content.Name{Scheme: m.Store, Name: alias.Name})
			}
		}
	}
	return composed
}

type catalogueVerifyTarget struct{ store, object string }

func (p *runtimeProviders) catalogueHosted() ([]hostedModel, error) {
	p.mu.Lock()
	files, _, err := p.read()
	p.mu.Unlock()
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Declaration.Name == modelHostName && !file.Disabled && file.Source == declarationSourceOperator {
			_, hosted := readHostDeclaration(registrywire.DeclarationList{Declarations: []registrywire.DeclarationState{{Declaration: file.Declaration.wire()}}})
			return hosted, nil
		}
	}
	return nil, nil
}

func verifyCatalogueModels(ctx context.Context, sources []storageservice.DesignatedSource, targets []catalogueVerifyTarget) error {
	var failures []error
	for _, target := range targets {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, source := range sources {
			if source.Reader == nil || !slices.Contains(source.Stores, target.store) {
				continue
			}
			// Verify only queues work. Its immediate result never establishes
			// identity; a later composition must carry live hashed evidence.
			if page, err := source.Reader.Verify(target.object); err != nil {
				failures = append(failures, err)
			} else if page.Outcome != content.SourcePageOutcomePage {
				failures = append(failures, fmt.Errorf("catalogue verification: %s", page.Outcome))
			}
			break
		}
	}
	return errors.Join(failures...)
}

// catalogueVerifyTargets selects work, never identity: a currently hosted,
// digestless singleton with a curated size. The source's existing on-demand
// hash scheduler owns deduplication, cancellation and stamp-bound evidence.
func catalogueVerifyTargets(composed storageservice.ComposedInventory, hosted []hostedModel, entries []modelwire.FitEntry) []catalogueVerifyTarget {
	current := map[string]bool{}
	for _, store := range composed.Stores {
		current[store.Name] = store.Placement == content.PlacementLocal && store.Present && store.Domain == "" && len(store.Errors) == 0
	}
	var targets []catalogueVerifyTarget
	for _, mh := range composed.Manifests {
		m := mh.Manifest
		if !current[m.Store] || m.Kind != modelDescriptor || m.SupersededBy != "" || len(m.Entries) != 1 {
			continue
		}
		e := m.Entries[0]
		if e.Evidence != content.EvidenceNone || e.Digest != "" || e.Role != "" && e.Role != "weights" {
			continue
		}
		if !slices.ContainsFunc(hosted, func(h hostedModel) bool { return h.Store == m.Store && h.Object == m.ID }) || !slices.ContainsFunc(entries, func(c modelwire.FitEntry) bool { return c.DownloadBytes == e.Size }) {
			continue
		}
		target := catalogueVerifyTarget{store: m.Store, object: m.ID}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	return targets
}
