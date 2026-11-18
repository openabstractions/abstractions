package main

import (
	"testing"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// unknownInventory answers Find unavailable, or, with listUnknown, finds
// nothing and answers List unavailable.
type unknownInventory struct {
	inventoryFake
	listUnknown bool
}

func (f *unknownInventory) Find(digest string) (content.InventoryPage, error) {
	f.asked = append(f.asked, digest)
	if f.listUnknown {
		return content.InventoryPage{Outcome: content.InventoryOutcomePage, Complete: true}, nil
	}
	return content.InventoryPage{Outcome: content.InventoryOutcomeUnavailable}, nil
}

func (f *unknownInventory) ListPages(int64) func(func(content.InventoryPage, error) bool) {
	return fakeInventoryPages(func(string) (content.InventoryPage, error) {
		return content.InventoryPage{Outcome: content.InventoryOutcomeUnavailable}, nil
	})
}

// An inventory that cannot answer yet, at Find or at List, gives Unknown:
// neither a copy nor an error that would start the download.
func TestSetupStepLookupIsUnknownWhileTheInventoryCannotAnswer(t *testing.T) {
	plan := setup.CodingModelPlan()
	for _, f := range []*unknownInventory{{}, {listUnknown: true}} {
		lookup, err := stepFindPinned(t.Context(), plan, inventoryAt(f))
		if err != nil || lookup.Local != nil || lookup.Hashing || !lookup.Unknown || len(f.asked) != 1 {
			t.Fatalf("list unknown %v: lookup %+v, %v after %d Finds", f.listUnknown, lookup, err, len(f.asked))
		}
	}
}
