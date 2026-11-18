package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	host "github.com/openabstractions/abstraction-facade/go/runtime"
	"github.com/openabstractions/abstraction-provider-kit/go/residency"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// A same-account program other than the current lender asks Rights whether a
// subject may borrow a model that has no digest yet. The check refuses it
// before any hash: the model's inventory source is never asked to hash, and
// the caller holds no wait.
func TestBorrowCheckOfAnotherProgramHashesNothing(t *testing.T) {
	r := testRights(t, t.TempDir())
	var options host.Options
	if err := r.configure(&options, runtimeComposedActions(options)); err != nil {
		t.Fatal(err)
	}
	if err := r.installContext(t.Context(), options.RightsActions, nil); err != nil {
		t.Fatal(err)
	}
	machine := installedPerMachine(t)
	inventory := filepath.Join(machine, "inventoryd.exe")
	lender := &providerSupervisor{file: providerFile{Source: declarationSourceInstallation,
		Declaration: providerDeclaration{Name: residencyName, Program: filepath.Join(machine, residencyProgram+".exe"), Contracts: []string{storageLoan}}}}
	providers := &runtimeProviders{supervisors: map[string]*providerSupervisor{
		residencyName: lender,
		modelHostName: {file: providerFile{Source: declarationSourceInstallation,
			Declaration: providerDeclaration{Name: modelHostName, Program: filepath.Join(machine, "modelhostd.exe")}}},
		"local-stores": {file: providerFile{Source: declarationSourceInstallation,
			Declaration: providerDeclaration{Name: "local-stores", Program: inventory, Contracts: []string{storageInventorySource}}}},
	}}
	b := &runtimeBorrow{rights: r, providers: providers}
	fresh := content.Manifest{ID: "sha256:" + strings.Repeat("a", 64), Store: "lmstudio", Kind: modelDescriptor, Addressing: content.AddressingContent,
		Entries: []content.Entry{{Role: "weights", Evidence: content.EvidenceNone, Locator: "oa-check/model.gguf"}}}
	peer, _ := applicationV3NativePeer(t)
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	// A hash, were one asked, ends the check's wait at once.
	reader := borrowVerifyReader{verified: make(chan string, 1), hashed: cancel}
	designated := []storageservice.DesignatedSource{{Program: inventory, Stores: []string{"lmstudio"}, Reader: reader}}
	b.sources = func(context.Context) []storageservice.DesignatedSource { return designated }
	observed := storageservice.ComposedInventory{Stores: []content.Store{{Name: "lmstudio", Placement: content.PlacementLocal}},
		Manifests: []content.ManifestHolders{{Manifest: fresh}}}
	if err := b.observe(t.Context(), observed, designated, inventoryGeneration{registry: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	resource := residency.ResourceModel(fresh.ID)
	if unhashed := b.unhashed.Load(); unhashed == nil || (*unhashed)[resource].id != fresh.ID {
		t.Fatal("the fresh model is not a hash target")
	}
	if b.authorize(ctx, peer, storage.BorrowAction, resource) {
		t.Fatal("another program's borrow check was designated")
	}
	select {
	case got := <-reader.verified:
		t.Fatalf("another program's borrow check had %s hashed", got)
	default:
	}
}
