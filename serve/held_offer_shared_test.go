package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/openabstractions/abstraction-identity/go/trustedpath"

	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A held, hashed file in a folder other accounts can write, as on a second
// drive, a NAS or a folder at the root of C:\, is hosted: the pass names
// it, and the load chooses its proof.
func TestHeldOfferHostsAFileOnASharedDrive(t *testing.T) {
	shared := t.TempDir()
	file := filepath.Join(shared, "a.gguf")
	if err := os.WriteFile(file, []byte("weights!"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Only the machine's owners may own a file trusted in place; this
	// account made the file.
	if err := trustedpath.CheckFile(file, trustedpath.MachineOwners()); err == nil {
		t.Skip("the trust check passes the test's file on this system")
	}
	digest := "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	composed := storageservice.ComposedInventory{
		Stores: []content.Store{{Name: "shared", Locator: shared}},
		Manifests: []content.ManifestHolders{{Manifest: content.Manifest{ID: "m-shared", Store: "shared", Kind: "abstraction.model/descriptor@1",
			Entries: []content.Entry{{Role: "weights", Digest: digest, Size: 8, Evidence: content.EvidenceHashed, Locator: "a.gguf"}}}}},
	}
	if got := hashedFiles(composed, nil)[digest]; got != (heldFile{"shared", "m-shared"}) {
		t.Fatalf("the file on a shared drive is held at %+v, want it hosted", got)
	}
}
