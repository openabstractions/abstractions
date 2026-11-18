package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

func TestBorrowInstallationKeepsBlockAndRemovalForTheExactModel(t *testing.T) {
	r := testRights(t, t.TempDir())
	var options host.Options
	if err := r.configure(&options, runtimeComposedActions(options)); err != nil {
		t.Fatal(err)
	}
	if err := r.installContext(t.Context(), options.RightsActions, nil); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "modelhostd.exe")
	subject := rwire.Subject{Account: r.owner, Program: program}
	resource := residency.ResourceModel("sha256:" + strings.Repeat("a", 64))
	other := residency.ResourceModel("sha256:" + strings.Repeat("b", 64))
	install := func(resource string) {
		t.Helper()
		if err := r.installFor(t.Context(), []string{program}, []installationRule{{storage.BorrowAction, resource}}); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(resource string, want rwire.DecisionOutcome) {
		t.Helper()
		if got := r.policy.DecideContext(t.Context(), subject, storage.BorrowAction, resource); got.Outcome != want {
			t.Fatalf("decide %s = %+v, want %v", resource, got, want)
		}
	}
	install(resource)
	decide(resource, rwire.DecisionOutcomePermitted)
	decide(other, rwire.DecisionOutcomeNotGranted)
	if err := r.policy.Set(subject, storage.BorrowAction, resource, false); err != nil {
		t.Fatal(err)
	}
	install(resource)
	decide(resource, rwire.DecisionOutcomeDenied)
	if err := r.policy.Revoke(subject, storage.BorrowAction, resource); err != nil {
		t.Fatal(err)
	}
	install(resource)
	decide(resource, rwire.DecisionOutcomeNotGranted)
}

// Architect ruling 2026-12-06: a model is enrolled for Borrow by its store's
// provenance and its lent digests. The store is read, local, without a domain
// and accepted for a shipped inventory source; every lent entry has a hashed
// or named digest, name-addressed included; no second store publishes the id
// with other digests.
func TestBorrowEnrollmentAcceptsCurrentTrustedLocalManifestOnly(t *testing.T) {
	shipped := filepath.Join(t.TempDir(), "inventoryd.exe")
	foreign := filepath.Join(t.TempDir(), "inventoryd.exe")
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	weights := content.Entry{Role: "weights", Digest: digest("c"), Evidence: content.EvidenceHashed, Locator: "model.gguf"}
	license := content.Entry{Role: "license", Evidence: content.EvidenceNone, Locator: "LICENSE"}
	m := content.Manifest{ID: digest("a"), Store: "store", Kind: modelDescriptor, Addressing: content.AddressingContent,
		Entries: []content.Entry{weights, license}}
	for _, name := range []string{"present", "missing", "superseded", "stale store", "foreign source", "store with domain", "remote store",
		"name addressed hashed", "name addressed undigested", "name addressed foreign evidence", "second store same digest", "second store other digest", "unread second store",
		"store name shared with a foreign source", "store name reported twice"} {
		t.Run(name, func(t *testing.T) {
			manifest := m
			manifest.Entries = slices.Clone(m.Entries)
			current := storageservice.ComposedInventory{Stores: []content.Store{{Name: m.Store, Placement: content.PlacementLocal}},
				Manifests: []content.ManifestHolders{{Manifest: manifest}}}
			designated := []storageservice.DesignatedSource{{Program: shipped, Stores: []string{m.Store}}}
			second := func(d string, errors []content.StoreError) {
				other := manifest
				other.Store, other.Entries = "other", []content.Entry{{Role: "weights", Digest: d, Evidence: content.EvidenceHashed, Locator: "x.gguf"}}
				current.Stores = append(current.Stores, content.Store{Name: "other", Placement: content.PlacementLocal, Errors: errors})
				current.Manifests = append(current.Manifests, content.ManifestHolders{Manifest: other})
			}
			want := true
			switch name {
			case "missing":
				current.Manifests, want = nil, false
			case "superseded":
				current.Manifests[0].Manifest.SupersededBy, want = digest("b"), false
			case "stale store":
				current.Stores[0].Errors, want = []content.StoreError{{Detail: storage.StaleObservationError}}, false
			case "foreign source":
				designated[0].Program, want = foreign, false
			case "store with domain":
				current.Stores[0].Domain, want = "remote", false
			case "remote store":
				current.Stores[0].Placement, want = content.PlacementRemote, false
			case "name addressed hashed":
				current.Manifests[0].Manifest.Addressing = content.AddressingName
			case "name addressed undigested":
				current.Manifests[0].Manifest.Addressing = content.AddressingName
				current.Manifests[0].Manifest.Entries = append(current.Manifests[0].Manifest.Entries,
					content.Entry{Role: "projector", Evidence: content.EvidenceNone, Locator: "mmproj.gguf"})
				want = false
			case "name addressed foreign evidence":
				current.Manifests[0].Manifest.Addressing = content.AddressingName
				current.Manifests[0].Manifest.Entries[0].Evidence, want = content.EvidenceForeign, false
			case "second store same digest":
				second(weights.Digest, nil)
			case "second store other digest":
				second(digest("d"), nil)
				want = false
			case "store name shared with a foreign source":
				designated, want = append(designated, storageservice.DesignatedSource{Program: foreign, Stores: []string{m.Store}}), false
			case "store name reported twice":
				current.Stores, want = append(current.Stores, current.Stores[0]), false
			case "unread second store":
				second(digest("d"), []content.StoreError{{Detail: storage.StaleObservationError}})
			}
			got := borrowModelResources(current, shippedStores(designated, []string{shipped}))
			if got[residency.ResourceModel(m.ID)] != want {
				t.Fatalf("exact borrow resources = %v, want enrolled %v", got, want)
			}
		})
	}
}
