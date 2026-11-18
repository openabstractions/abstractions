package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
)

// Removing an entry whose Setup Keep record cannot be cleared answers
// unavailable with the persistence reason; the descriptor removal stands.
func TestApplicationRemoveReportsRecordsItCouldNotClear(t *testing.T) {
	d, operator, _, _ := activationFixture(t, time.Second)
	if err := os.WriteFile(filepath.Join(d.dir, setupKeptFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := d.remove(context.Background(), operator, "editor")
	if got.Outcome != wire.ApplicationOutcomeUnavailable || got.Reason != "persistence" {
		t.Fatalf("a removal whose Setup Keep could not be cleared answered %+v", got)
	}
	if _, ok := d.descriptors["editor"]; ok {
		t.Fatal("the descriptor removal was undone")
	}
}
