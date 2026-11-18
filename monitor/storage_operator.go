package main

import (
	"context"
	"errors"

	facade "github.com/openabstractions/abstraction-facade/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
)

// panelStorageOperator resolves abstraction.storage/operator@1, the
// inventory reads that list every record the storage composes for the
// person's operator programs. Setup and the Models and Storage pages read
// through it; reading a file's bytes still needs content.read.
func panelStorageOperator(ctx context.Context, need facade.Requirements) (*content.StorageOperatorClient, error) {
	return panelMachine().ResolveStorageOperator(ctx, need)
}

// inventoryRefusal is the outcome a page list ended with, when err is the
// generated list helper's refusal of a page.
func inventoryRefusal(err error) (content.InventoryOutcome, bool) {
	var refused *content.ListRefusal
	if !errors.As(err, &refused) {
		return 0, false
	}
	outcome, ok := content.ParseInventoryOutcome(refused.Outcome)
	return outcome, ok
}
