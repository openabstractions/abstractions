package main

import (
	"testing"
	"testing/synctest"

	router "github.com/openabstractions/abstraction-router/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

func TestInventoryProvenanceStopJoinsCacheRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newInventoryProvenance(&runtimeProviders{}, router.New(), nil)
		// Hold the producer's cache reader join at an inert boundary.
		p.installed.reading.Add(1)
		p.start(t.Context())
		synctest.Wait()
		closed := make(chan struct{}, 2)
		for range cap(closed) {
			go func() {
				p.stop()
				closed <- struct{}{}
			}()
		}
		synctest.Wait()
		if len(closed) != 0 {
			t.Error("provenance stop returned before the cache reader joined")
		}
		p.installed.reading.Done()
		for range cap(closed) {
			<-closed
		}
	})
}

func TestInventoryProvenanceStopBeforeStartSealsProducer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := newInventoryProvenance(&runtimeProviders{}, router.New(), nil)
		p.stop()
		p.changed()
		p.start(t.Context())
		synctest.Wait()
		if p.done != nil {
			t.Fatal("provenance registered a producer after stop")
		}
	})
}

func TestHeldObjectsPreservesEveryManifestEntry(t *testing.T) {
	manifest := content.Manifest{ID: "recipe", Kind: modelDescriptor, Store: "source",
		Names: []content.Name{{Name: "picture"}}, Descriptor: map[string]string{"family": "picture"},
		Entries: []content.Entry{
			{Role: "weights", Digest: "sha256:main", Evidence: content.EvidenceNamed},
			{Role: "text_encoder", Digest: "sha256:encoder", Evidence: content.EvidenceForeign},
			{Role: "vae", Evidence: content.EvidenceNone},
		}}
	got := heldObjects(storageservice.ComposedInventory{Manifests: []content.ManifestHolders{{Manifest: manifest}}})
	if len(got) != 3 {
		t.Fatalf("kept %d entries, want all three", len(got))
	}
	for index, entry := range got {
		if entry.Manifest != "recipe" || entry.Entry != index || entry.EntryRole != manifest.Entries[index].Role || entry.Object != "" || entry.Evidence != manifest.Entries[index].Evidence {
			t.Fatalf("entry %d became a whole-manifest object or lost its role: %+v", index, entry)
		}
	}
	if got[0].Digest != "sha256:main" || got[1].Digest != "sha256:encoder" || got[2].Digest != "" {
		t.Fatalf("entry evidence collapsed or invented: %+v", got)
	}
}
