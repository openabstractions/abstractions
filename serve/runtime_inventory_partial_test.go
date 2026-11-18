package main

import (
	"context"
	"errors"
	"github.com/openabstractions/abstraction-identity/go/trustedpath/trustedpathtest"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	rwire "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	router "github.com/openabstractions/abstraction-router/go"
	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	"github.com/openabstractions/abstraction-storage/go/modelpack"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	watch "github.com/openabstractions/abstraction-watch/go"
)

func TestInventoryProvenanceParksEmptyAndWakesForRightsCommit(t *testing.T) {
	providers, directory, program := registry3LegacyFixture(t)
	var directoryLookups atomic.Int64
	providers.registrationDirectory = func() *applicationDirectory {
		directoryLookups.Add(1)
		return directory
	}
	rights := testRights(t, t.TempDir())
	t.Cleanup(rights.close)
	if err := rights.install([]string{ActionInventoryProvide}, nil); err != nil {
		t.Fatal(err)
	}
	// Exercise the real policy commit broadcast on its own. The separate
	// native policy-file recovery path has its own test.
	rights.path = ""
	recovery, stop := startInferenceRightsRecovery(rights, nil)
	t.Cleanup(stop)
	worker := newInventoryProvenance(providers, router.New(), providers.report)
	worker.rights = recovery
	if watch.DirsDeclared() == watch.Native {
		folders := packFolders(t.TempDir())
		admissions, err := modelpack.OpenAdmissions(folders.admissions)
		if err != nil {
			t.Fatal(err)
		}
		catalogue, err := modelpack.OpenCatalogue(modelpack.CatalogueOptions{Context: t.Context(), Dir: folders.catalogue})
		if err != nil {
			t.Fatal(err)
		}
		worker.packing = newRuntimePacking(t.Logf)
		worker.packing.store.Store(&packageStore{catalogue: catalogue, admissions: admissions, folders: folders})
	}
	ctx, cancel := testWaitContext(t, t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.run(ctx)
	}()
	defer func() { cancel(); <-done }()

	eventuallyInTest(t, "the initial Inventory publication", func() bool {
		return providers.pathFolders.Load() != nil
	})
	// The held-offer pass reads Registry once. The production selector checks
	// whether Registry is attached, then
	// enters its projection once. None is called by the fixture again.
	const lookupsPerRefresh = 3
	if got := directoryLookups.Load(); got < lookupsPerRefresh || got > 2*lookupsPerRefresh {
		t.Fatalf("initial Registry directory lookups = %d, want %d", got, lookupsPerRefresh)
	}
	// The folders this test just made can report their own creation after the
	// watches are armed. That is one change, read once; a loaded machine
	// delivers it late.
	const settled = 5 * time.Second
	parked, since := directoryLookups.Load(), time.Now()
	eventuallyInTest(t, "the startup's own folder changes ending", func() bool {
		if now := directoryLookups.Load(); now != parked {
			parked, since = now, time.Now()
		}
		return time.Since(since) >= settled
	})
	if parked > 2*lookupsPerRefresh {
		t.Fatalf("startup made %d Registry directory lookups, want at most %d", parked, 2*lookupsPerRefresh)
	}
	first := providers.pathFolders.Load()
	// Cover two former 30-second refresh intervals, with five seconds
	// of margin to observe a late refresh.
	const inventoryQuietWindow = 2*heldRefresh + 5*time.Second
	quiet := time.NewTimer(inventoryQuietWindow)
	defer quiet.Stop()
	select {
	case <-ctx.Done():
		t.Fatal("test deadline elapsed before the healthy empty observation ended")
	case <-quiet.C:
	}
	if got := directoryLookups.Load(); got != parked || providers.pathFolders.Load() != first {
		t.Fatalf("empty Inventory refreshed while parked, Registry directory lookups = %d after %d at startup", got, parked)
	}

	subject := rwire.Subject{Account: rights.owner, Program: program}
	if err := rights.policy.Set(subject, ActionInventoryProvide, ResourceStore("fixture-store"), true); err != nil {
		t.Fatal(err)
	}
	eventuallyInTest(t, "Inventory publication after the real Rights commit", func() bool {
		return providers.pathFolders.Load() != first
	})
	if got := directoryLookups.Load(); got != parked+lookupsPerRefresh {
		t.Fatalf("one Rights commit left %d Registry directory lookups, want %d", got, parked+lookupsPerRefresh)
	}
	t.Log("one startup Inventory refresh, 65 seconds without another, one refresh after the Rights commit")
}

type blockedPathFixtureInventory struct {
	fixtureInventory
	ctx     context.Context
	entered chan struct{}
	release <-chan struct{}
	store   content.Store
}

func (s blockedPathFixtureInventory) Snapshot(string, int64) (content.SourcePage, error) {
	close(s.entered)
	select {
	case <-s.ctx.Done():
		return content.SourcePage{}, s.ctx.Err()
	case <-s.release:
		return content.SourcePage{Outcome: content.SourcePageOutcomePage, Complete: true,
			Stores: []content.Store{s.store}}, nil
	}
}

func TestInventoryPathViewRejectsRegistryChangeDuringSnapshot(t *testing.T) {
	providers, _, program := registry3LegacyFixture(t)
	providers.registrationDirectory = nil // use the legacy declaration owner's durable test directory
	providers.timing = defaultProviderTiming
	worker := newInventoryProvenance(providers, router.New(), providers.report)
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	store := content.Store{Name: "ollama", Present: true, Placement: content.PlacementLocal, Locator: t.TempDir()}
	release := make(chan struct{})
	reader := blockedPathFixtureInventory{ctx: ctx, entered: make(chan struct{}), release: release, store: store}
	generation := inventoryGeneration{readiness: providers.inventoryGeneration()}
	providers.notePathFolders(storageservice.ComposedInventory{Stores: []content.Store{store}}, true, generation)
	if _, err := providers.pathReaderFolders(); err != nil {
		t.Fatal("the complete fixture view was unavailable before a new declaration:", err)
	}
	first := providers.pathFolders.Load()
	observation := inventoryObservation{generation: generation, complete: true, sources: []storageservice.DesignatedSource{
		{Program: program, Stores: []string{store.Name}, Reader: reader},
	}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.refresh(ctx, observation)
	}()
	defer func() { cancel(); <-done }()
	awaitPublicationTest(t, ctx, reader.entered, "the current source entering Snapshot")

	newSource := registry3LegacyFile("new-inventory", program)
	newSource.Declaration.Contracts = []string{storageInventorySource}
	newSource.Declaration.Models = nil
	newSource.Declaration.Resources = []string{ResourceStore("huggingface")}
	newSource.Declaration.Activation = wire.ActivationAttach.String()
	_, revision, err := providers.readCached()
	if err != nil {
		t.Fatal(err)
	}
	if change := providers.addAdmitted(ctx, revision, newSource, nil); change.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("new Inventory declaration was not applied: %+v", change)
	}
	if _, err := providers.pathReaderFolders(); err == nil {
		t.Fatal("the old folder view remained authoritative while Snapshot was blocked")
	}
	close(release)
	awaitPublicationTest(t, ctx, done, "the obsolete Inventory Snapshot returning")
	if providers.pathFolders.Load() != first {
		t.Fatal("the obsolete Inventory Snapshot published after the new declaration")
	}
	if _, err := providers.pathReaderFolders(); err == nil {
		t.Fatal("the obsolete Inventory Snapshot made the new source's folders look safe")
	}
}

func TestInventoryPathViewFollowsDurableProviderCommitBeforeProjection(t *testing.T) {
	providers, directory, program := registry3LegacyFixture(t)
	providers.timing = defaultProviderTiming
	ctx, cancel := testWaitContext(t, t.Context())
	defer cancel()
	declare := func(name, program, store string) wire.DeclarationChange {
		file := registry3LegacyFile(name, program)
		file.Declaration.Contracts = []string{storageInventorySource}
		file.Declaration.Models = nil
		file.Declaration.Resources = []string{ResourceStore(store)}
		_, revision, err := providers.readCachedContext(ctx)
		if err != nil {
			return wire.DeclarationChange{Outcome: wire.DeclarationEditOutcomeUnavailable, Reason: err.Error()}
		}
		return providers.addAdmitted(ctx, revision, file, nil)
	}
	ready := func(name, store string) {
		t.Helper()
		s := providers.lookup(name)
		if s == nil {
			t.Fatalf("the Registry did not project %s", name)
		}
		s.mu.Lock()
		s.accepted = []string{ResourceStore(store)}
		s.mu.Unlock()
		s.set(wire.DeclarationReadinessReady, "")
	}
	if result := declare("first-inventory", program, "ollama"); result.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("first Inventory declaration: %+v", result)
	}
	ready("first-inventory", "ollama")
	readiness := providers.inventoryGeneration()
	before := providers.observeInventory(ctx, false)
	if !before.complete || len(before.sources) != 1 {
		t.Fatalf("initial Inventory needs one complete source: complete=%v sources=%d", before.complete, len(before.sources))
	}
	worker := newInventoryProvenance(providers, router.New(), providers.report)
	store := content.Store{Name: "ollama", Present: true, Placement: content.PlacementLocal, Locator: t.TempDir()}
	before.generation.readiness = readiness
	providers.notePathFolders(storageservice.ComposedInventory{Stores: []content.Store{store}}, before.complete, before.generation)
	directory.mu.Lock()
	directory.notifyDirectoryLocked() // this is also the unrelated presence notification
	directory.mu.Unlock()
	if _, err := providers.pathReaderFolders(); err != nil {
		t.Fatal("an unrelated directory notice invalidated an authoritative Inventory view:", err)
	}

	secondProgram := filepath.Join(t.TempDir(), filepath.Base(program))
	image, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secondProgram, image, 0o700); err != nil {
		t.Fatal(err)
	}
	secondProgram = trustedpathtest.PlaceFile(t, secondProgram)
	entered, release := make(chan struct{}), make(chan struct{})
	directory.programConfigReconcile = func(ctx context.Context, _ map[appliedRule]bool, _ func() error) error {
		close(entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-release:
			return nil
		}
	}
	result := make(chan wire.DeclarationChange, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		result <- declare("second-inventory", secondProgram, "huggingface")
	}()
	defer func() { cancel(); <-done }()
	awaitPublicationTest(t, ctx, entered, "the post-commit Config reconciliation")
	files, _, _, err := directory.programProviderSnapshot(ctx)
	if err != nil || !slices.ContainsFunc(files, func(f providerFile) bool {
		return f.Declaration.Name == "second-inventory" && !f.Disabled
	}) {
		t.Fatalf("the authoritative enabled Inventory declaration is missing: %+v (%v)", files, err)
	}
	select {
	case <-readiness:
		t.Fatal("the test must hold provider projection before its supervisor notice")
	default:
	}
	if _, err := providers.pathReaderFolders(); !errors.Is(err, errInventoryViewChanged) {
		t.Fatalf("the durable provider index did not retire the previous path view: %v", err)
	}

	during := providers.observeInventory(ctx, false)
	if len(during.sources) != 1 || during.complete || !during.retry {
		t.Fatalf("the enabled declaration lacking a supervisor looked complete: complete=%v retry=%v sources=%d", during.complete, during.retry, len(during.sources))
	}
	respond := make(chan struct{})
	close(respond)
	during.sources[0].Reader = blockedPathFixtureInventory{ctx: ctx, entered: make(chan struct{}), release: respond, store: store}
	worker.refresh(ctx, during)
	if _, err := providers.pathReaderFolders(); err == nil {
		t.Fatal("recomposing while provider projection was blocked granted path authority")
	}
	close(release)
	if out := awaitPublicationTest(t, ctx, result, "the provider edit after projection"); out.Outcome != wire.DeclarationEditOutcomeApplied {
		t.Fatalf("second Inventory declaration: %+v", out)
	}
	if unready := providers.observeInventory(ctx, false); unready.complete || len(unready.sources) != 1 {
		t.Fatalf("a projected but unready source granted path completeness: complete=%v sources=%d", unready.complete, len(unready.sources))
	}
	ready("second-inventory", "huggingface")
	if after := providers.observeInventory(ctx, false); !after.complete || len(after.sources) != 2 {
		t.Fatalf("a checked pair did not restore completeness: complete=%v sources=%d", after.complete, len(after.sources))
	}
}

type reconnectingFixtureInventory struct {
	fixtureInventory
	err   error
	reads int
}

func (s *reconnectingFixtureInventory) Snapshot(cursor string, limit int64) (content.SourcePage, error) {
	s.reads++
	if s.err != nil {
		return content.SourcePage{}, s.err
	}
	return s.fixtureInventory.Snapshot(cursor, limit)
}

func TestInventoryRefreshRequestsHostRecoveryAfterOnlySourceRedials(t *testing.T) {
	p, o := checkedHostRecoveryFixture(t)
	p.timing.inventoryBudget = time.Second
	provenance := newInventoryProvenance(p, o.router, p.report)
	t.Cleanup(provenance.installed.wait)
	probe := &reconnectingFixtureInventory{fixtureInventory: fixtureInventory{object: true}, err: io.ErrClosedPipe}
	observation := inventoryObservation{sources: []storageservice.DesignatedSource{
		{Program: "fixture-inventoryd", Stores: []string{"huggingface"}, Reader: probe},
	}}
	ctx := t.Context()
	// The runtime published its host view held for a damaged declaration: a
	// pass's edit goes ahead on it, and a source redial asks for recovery.
	if err := p.reconcileHostBindings(ctx, true); err != nil {
		t.Fatal(err)
	}
	held := *p.hostBindings.current.Load()
	held.held = true
	p.hostBindings.current.Store(&held)
	provenance.refresh(ctx, observation)
	if probe.reads != 1 || !slices.Equal(provenance.unansweredSources, []string{observation.sources[0].Program}) {
		t.Fatalf("sole failed source: %d reads, unanswered %v", probe.reads, provenance.unansweredSources)
	}
	select {
	case <-p.hostBindings.recovery:
		t.Fatal("a failed inventory answer was considered a reconnect")
	default:
	}
	probe.err = nil
	provenance.refresh(ctx, observation)
	if probe.reads != 2 || len(provenance.unansweredSources) != 0 {
		t.Fatalf("redialed source: %d reads, unanswered %v", probe.reads, provenance.unansweredSources)
	}
	select {
	case <-p.hostBindings.recovery:
	default:
		t.Fatal("the checked inventory redial did not request host recovery")
	}
}

func heldNames(held []router.HeldObject) []string {
	var out []string
	for _, o := range held {
		out = append(out, o.Store+":"+o.Descriptor["family"])
	}
	slices.Sort(out)
	return out
}

func unreadStore(name, detail string) content.Store {
	return content.Store{Name: name, Present: true, Placement: content.PlacementLocal,
		Errors: []content.StoreError{{Kind: content.StoreErrorKindOther, Detail: detail}}}
}

// A store whose source did not answer keeps what the router was last told
// of it, and a store answered from an earlier observation keeps that
// observation's models; both read as incomplete to the model host's
// reconciler, which keeps their entries. A store read now is as read.
func TestAnUnreadStoreKeepsWhatWasLastRead(t *testing.T) {
	last := []router.HeldObject{
		{Store: "huggingface", Names: []string{"test/Seed-GGUF:Seed-1B-Q4_K_M.gguf"}, Descriptor: map[string]string{"family": "seed-1b"}},
		{Store: "lmstudio", Names: []string{"test/Old-GGUF/Old-Q4_K_M.gguf"}, Descriptor: map[string]string{"family": "old"}},
	}
	composed := storageservice.ComposedInventory{
		Incomplete: []string{"inventoryd"},
		Stores: []content.Store{
			unreadStore("huggingface", storage.UnansweredSourceError),
			{Name: "lmstudio", Present: true, Placement: content.PlacementLocal},
			unreadStore("jan", storage.StaleObservationError+"2026-11-01T14:00:00Z"),
		},
		Manifests: []content.ManifestHolders{
			heldGGUF("lmstudio", "lms-tiny", "sha256:aa", map[string]string{"family": "tiny-135m"}),
			heldGGUF("jan", "jan-fresh", "sha256:bb", map[string]string{"family": "fresh-0.5b"}),
		},
	}
	missed := map[string]int{}
	held, current, gone := boundUnread(missed, last, composed)
	if want := []string{"huggingface:seed-1b", "jan:fresh-0.5b", "lmstudio:tiny-135m"}; !slices.Equal(heldNames(held), want) {
		t.Fatalf("held %v, want %v", heldNames(held), want)
	}
	if len(gone) != 0 || missed["huggingface"] != 1 || missed["jan"] != 1 || missed["lmstudio"] != 0 {
		t.Fatalf("gone %v, missed %v", gone, missed)
	}
	complete, _ := discoveredModels(current, nil)
	if complete["huggingface"] || complete["jan"] || !complete["lmstudio"] {
		t.Fatalf("complete stores %v, want lmstudio alone", complete)
	}
}

// A store unread for missedLimit refreshes in a row counts as read and empty:
// the router is told nothing of it and the reconciler drops its entries. A
// store read again in between starts its count over.
func TestAStoreUnreadPastTheBoundCountsAsGone(t *testing.T) {
	last := []router.HeldObject{
		{Store: "huggingface", Names: []string{"test/Seed-GGUF:Seed-1B-Q4_K_M.gguf"}, Descriptor: map[string]string{"family": "seed-1b"}},
	}
	unanswered := storageservice.ComposedInventory{Incomplete: []string{"inventoryd"},
		Stores: []content.Store{unreadStore("huggingface", storage.UnansweredSourceError)}}
	stale := storageservice.ComposedInventory{
		Stores:    []content.Store{unreadStore("huggingface", storage.StaleObservationError+"2026-11-01T14:00:00Z")},
		Manifests: []content.ManifestHolders{heldGGUF("huggingface", "sha256:aa", "sha256:aa", map[string]string{"family": "seed-1b"})},
	}
	read := storageservice.ComposedInventory{Stores: []content.Store{{Name: "huggingface", Present: true, Placement: content.PlacementLocal}},
		Manifests: stale.Manifests}
	missed := map[string]int{}
	held := last
	// Unanswered and stale refreshes alternate: both count.
	for i := 1; i < missedLimit; i++ {
		composed := unanswered
		if i%2 == 0 {
			composed = stale
		}
		var gone []string
		held, _, gone = boundUnread(missed, held, composed)
		if len(gone) != 0 || len(held) != 1 {
			t.Fatalf("refresh %d: gone %v, held %v", i, gone, heldNames(held))
		}
	}
	held, current, gone := boundUnread(missed, held, unanswered)
	if !slices.Equal(gone, []string{"huggingface"}) || len(held) != 0 {
		t.Fatalf("after %d unread refreshes: gone %v, held %v", missedLimit, gone, heldNames(held))
	}
	complete, found := discoveredModels(current, nil)
	if !complete["huggingface"] || len(found) != 0 {
		t.Fatalf("a store past the bound reads complete %v with %v, want complete and empty", complete, found)
	}
	entries := []hostedModel{{Name: "seed-1b", Store: "huggingface", Object: "sha256:aa"}}
	if next := reconcileHosted(entries, complete, found, nil, listedObjects(current)); len(next) != 0 {
		t.Fatalf("the reconciler kept %v from a store past the bound", names(next))
	}

	// Read again, the store is as read and its count starts over.
	held, current, gone = boundUnread(missed, held, read)
	if len(gone) != 0 || missed["huggingface"] != 0 || !slices.Equal(heldNames(held), []string{"huggingface:seed-1b"}) {
		t.Fatalf("read again: gone %v, missed %v, held %v", gone, missed, heldNames(held))
	}
	if complete, found := discoveredModels(current, nil); !complete["huggingface"] || len(found) != 1 {
		t.Fatalf("read again: complete %v, found %v", complete, found)
	}
}
