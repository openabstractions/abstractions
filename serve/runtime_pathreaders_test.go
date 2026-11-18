package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	storage "github.com/openabstractions/abstraction-storage/go"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	lend "github.com/openabstractions/abstraction-storage/go/abstraction/storage/lend"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
)

// Ruling 2026-11-24 item 49.4: a folder an application publishes as the App
// Model kind model_folders is a folder another program reads; a sibling
// folder whose name only starts the same is not inside it. A reading that
// fails counts every file as read, and applications are asked only about a
// file in OA's own folders.
func TestPathReadersCountPublishedModelFolders(t *testing.T) {
	own, outside := t.TempDir(), t.TempDir()
	published := filepath.Join(own, "extra")
	var logs strings.Builder
	asked := 0
	var answer error
	r := pathReaders{
		jobs: own,
		view: func() (pathReaderView, error) { return pathReaderView{}, nil },
		published: func() ([]string, error) {
			asked++
			return []string{published}, answer
		},
		logf: func(format string, args ...any) { logs.WriteString(format + "\n") },
	}
	file := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("weights"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	inside, sibling := file(filepath.Join(published, "diffusion", "model.safetensors")), file(filepath.Join(own, "extra2", "model.safetensors"))
	for path, read := range map[string]bool{inside: true, sibling: false} {
		if got := r.reads(path); got != read {
			t.Errorf("%s: read %v, want %v; log:\n%s", path, got, read, logs.String())
		}
	}
	before := asked
	if !r.reads(file(filepath.Join(outside, "model.safetensors"))) || asked != before {
		t.Fatalf("a file outside OA's folders: asked the applications %d more times", asked-before)
	}
	answer = errors.New("the instance did not answer")
	if !r.reads(sibling) {
		t.Fatalf("a file counted as unread while an application's folders could not be read; log:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "the folders applications publish could not be read") {
		t.Fatalf("no line says why; log:\n%s", logs.String())
	}
}

// One reading of the published folders, its error included, serves the
// checks of a pass; each pass reads afresh before the catalogue's lock, and a
// check never reads the applications itself.
func TestFolderCacheKeepsOneReadingPerPass(t *testing.T) {
	reads := 0
	var fail error
	c := &folderCache{read: func(context.Context) ([]string, error) { reads++; return []string{"a"}, fail }}
	if _, err := c.get(); err == nil || reads != 0 {
		t.Fatalf("a check before any reading answered or read: %v, %d readings", err, reads)
	}
	fail = errors.New("down")
	c.refresh(t.Context())
	for range 2 {
		if _, err := c.get(); err == nil {
			t.Fatal("a failed reading answered")
		}
	}
	if reads != 1 {
		t.Fatalf("%d readings of a failed pass, want 1", reads)
	}
	fail = nil
	c.refresh(t.Context())
	for range 3 {
		if got, err := c.get(); err != nil || !slices.Equal(got, []string{"a"}) {
			t.Fatalf("folders %v (%v)", got, err)
		}
	}
	if reads != 2 {
		t.Fatalf("%d readings, want 2", reads)
	}
	c.mu.Lock()
	c.at = time.Now().Add(-linkCacheFor)
	c.mu.Unlock()
	if _, err := c.get(); err == nil || reads != 2 {
		t.Fatalf("a stale reading answered or a check read: %v, %d readings", err, reads)
	}
}

// An application's folder counts only on a local volume; a UNC or device
// path is never opened.
func TestLocalFolderRefusesNetworkAndDevicePaths(t *testing.T) {
	local := t.TempDir()
	if !localFolder(local) || localFolder("relative") {
		t.Fatalf("local %q", local)
	}
	if runtime.GOOS == "windows" {
		if !localFolder(`\\?\C:\models`) {
			t.Error(`\\?\C:\models is a local folder`)
		}
		for _, path := range []string{`\\server\share\models`, `\\.\pipe\x`, `\\?\UNC\server\share`} {
			if localFolder(path) {
				t.Errorf("%s counted as local", path)
			}
		}
	}
}

// Provider kit INF-MP16: a file outside OA's own model folders, the job
// store and Setup's own stores, counts as read, whatever folder another
// program reads; a file in either stays unread.
func TestPathReadersCountFilesOutsideOAsFolders(t *testing.T) {
	jobs, picture, elsewhere := t.TempDir(), t.TempDir(), t.TempDir()
	var logs strings.Builder
	r := pathReaders{jobs: jobs,
		view: func() (pathReaderView, error) {
			return pathReaderView{setup: map[string]string{"oa-picture": picture}}, nil
		},
		logf: func(format string, args ...any) { logs.WriteString(format + "\n") },
	}
	for path, read := range map[string]bool{
		filepath.Join(jobs, "results", "op-1"):             false,
		filepath.Join(picture, "set", "model.safetensors"): false,
		filepath.Join(elsewhere, "model.safetensors"):      true,
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("weights"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := r.reads(path); got != read {
			t.Errorf("%s: read %v, want %v; log:\n%s", path, got, read, logs.String())
		}
	}
	if !strings.Contains(logs.String(), "outside OA's own model folders") {
		t.Fatalf("no line says why; log:\n%s", logs.String())
	}
}

// Provider kit INF-MP16: only Setup's own stores pass unread, and only
// while no model host entry serves a model from them, as the entries read
// at the check say; with entries unreadable every Setup store counts.
// Every other local store with a root counts; a remote one names no folder
// here. A store's name only spelled like Setup's chat store is another
// program's.
func TestPathReaderViewKeepsOtherProgramsStores(t *testing.T) {
	root := t.TempDir()
	store := func(name string, placement content.Placement) content.Store {
		return content.Store{Name: name, Locator: filepath.Join(root, name), Placement: placement, Present: true}
	}
	composed := storageservice.ComposedInventory{Stores: []content.Store{
		store("ollama", content.PlacementLocal), store("oa-picture", content.PlacementLocal),
		store("oa-chat-0123456789abcdef01234567", content.PlacementLocal), store("oa-catalogue", content.PlacementLocal),
		store("peer", content.PlacementRemote), store("oa-chat-not-hex", content.PlacementLocal),
	}}
	v := pathReaderViewOf(composed)
	if v.err != nil || !slices.Equal(v.folders, []string{filepath.Join(root, "ollama"), filepath.Join(root, "oa-chat-not-hex")}) {
		t.Fatalf("view %+v", v)
	}
	served := v.servedFolders([]hostedModel{{Name: "chat", Store: "oa-catalogue", Object: "x"}}, nil)
	if !slices.Equal(served, []string{filepath.Join(root, "oa-catalogue")}) {
		t.Fatalf("served %v", served)
	}
	if all := v.servedFolders(nil, errors.New("unreadable")); len(all) != 3 {
		t.Fatalf("with the entries unreadable %v", all)
	}
	unread := composed
	unread.Stores = append(slices.Clone(composed.Stores), content.Store{Name: "lmstudio", Placement: content.PlacementLocal,
		Errors: []content.StoreError{{Detail: storage.UnansweredSourceError}}})
	if v := pathReaderViewOf(unread); v.err == nil {
		t.Fatal("a composition with an unanswered store answered")
	}
}

// The lend ledger is read page by page to its end; a refusal or an error
// is no answer, and the check then counts the file as read.
func TestReadLentLinksPages(t *testing.T) {
	pages := map[string]lend.LendPage{
		"":   {Outcome: lend.LendsOutcomePage, Lends: []lend.Lend{{Link: "a"}}, Continuation: "p2"},
		"p2": {Outcome: lend.LendsOutcomePage, Lends: []lend.Lend{{Link: "b"}}, Complete: true},
	}
	links, err := readLentLinks(func(c string, _ int64) (lend.LendPage, error) { return pages[c], nil })
	if err != nil || !slices.Equal(links, []string{"a", "b"}) {
		t.Fatalf("links %v (%v)", links, err)
	}
	if _, err := readLentLinks(func(string, int64) (lend.LendPage, error) {
		return lend.LendPage{Outcome: lend.LendsOutcomeNotPermitted}, nil
	}); err == nil {
		t.Fatal("a refused page answered")
	}
	r := pathReaders{view: func() (pathReaderView, error) { return pathReaderView{}, nil },
		lent: func() ([]string, error) { return nil, errors.New("down") }, logf: func(string, ...any) {}}
	file := filepath.Join(t.TempDir(), "x")
	if err := os.WriteFile(file, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !r.reads(file) {
		t.Fatal("an unread ledger counted the file as unread")
	}
}

// The running runtime's check counts every file as read until the
// inventory's refresh noted a composition, and the providers' view then
// answers it.
func TestRuntimePackingSetupReadsTheInventoryView(t *testing.T) {
	s := runtimePackingSetup(runtimeFlags{}, nil, nil, nil, nil)
	if _, err := s.readers.view(); err == nil {
		t.Fatal("a runtime with no inventory answered a view")
	}
	providers := &runtimeProviders{}
	if _, err := providers.pathReaderFolders(); err == nil {
		t.Fatal("a view before the first composition")
	}
	v := pathReaderView{folders: []string{t.TempDir()}}
	providers.pathFolders.Store(&v)
	got, err := providers.pathReaderFolders()
	if err != nil || !slices.Equal(got.folders, v.folders) {
		t.Fatalf("view %+v (%v)", got, err)
	}
}

func TestPathReadersKeepFileWhenRightsChangeDuringLendLookup(t *testing.T) {
	rights := testRights(t, t.TempDir())
	t.Cleanup(rights.close)
	if err := rights.install([]string{ActionInventoryProvide}, nil); err != nil {
		t.Fatal(err)
	}
	rights.path = "" // use the actual commit callback without a second file notice
	recovery, stop := startInferenceRightsRecovery(rights, nil)
	t.Cleanup(stop)
	epoch, _, _ := recovery.policyWatch()
	providers := &runtimeProviders{}
	providers.notePathFolders(storageservice.ComposedInventory{}, true, inventoryGeneration{rights: epoch})
	jobs := t.TempDir()
	file := filepath.Join(jobs, "model.safetensors")
	if err := os.WriteFile(file, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	readers := pathReaders{jobs: jobs, view: providers.pathReaderFolders}
	if readers.reads(file) {
		t.Fatal("the complete fixture view kept a file with no path readers")
	}

	ctx, cancel := testWaitContext(t, t.Context())
	entered, release := make(chan struct{}), make(chan struct{})
	readers.lent = func() ([]string, error) {
		close(entered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return nil, nil
		}
	}
	decision := make(chan bool, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		decision <- readers.reads(file)
	}()
	defer func() { cancel(); <-done }()
	awaitPublicationTest(t, ctx, entered, "the lend lookup after the initial Inventory view")
	if err := rights.policy.Set(rights.self(), ActionInventoryProvide, ResourceStore("fixture-store"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := providers.pathReaderFolders(); !errors.Is(err, errInventoryViewChanged) {
		t.Fatalf("the real Rights commit left the old view available: %v", err)
	}
	close(release)
	if !awaitPublicationTest(t, ctx, decision, "the final path removal decision") {
		t.Fatal("the catalogue was told it could remove a file using an obsolete Inventory view")
	}
}

// A source whose declared store the person did not grant (inventory.provide)
// is still designated with its other stores; that store's folder is
// unknown, so the composition cannot answer the check.
func TestInventorySourcesCompleteNeedsEveryDeclaredStore(t *testing.T) {
	declaration := providerDeclaration{Name: "inventoryd", Contracts: []string{storageInventorySource},
		Resources: []string{"store:ollama", "store:lmstudio"}}
	if inventoryStoresComplete(declaration, []string{"ollama"}) {
		t.Fatal("a source with an ungranted store counted complete")
	}
	if !inventoryStoresComplete(declaration, []string{"ollama", "lmstudio"}) {
		t.Fatal("a source with every store granted counted incomplete")
	}
	if inventoryStoresComplete(declaration, nil) {
		t.Fatal("a declared source left out counted complete")
	}
}

// A plain file in OA's own folders counts as read while the download
// archive's queue names a file it cannot resolve. A queued file that no
// longer exists is the only one skipped: its copy has landed.
func TestPathReadersCountAFileWhileAQueuedPathCannotBeResolved(t *testing.T) {
	jobs := t.TempDir()
	path := filepath.Join(jobs, "results", "model.safetensors")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("weights"), 0o600); err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	var queue []string
	r := pathReaders{jobs: jobs,
		view:   func() (pathReaderView, error) { return pathReaderView{}, nil },
		queued: func() ([]string, error) { return queue, nil },
		logf:   func(format string, args ...any) { logs.WriteString(format + "\n") },
	}
	queue = []string{filepath.Join(jobs, "landed.safetensors")}
	if r.reads(path) {
		t.Fatalf("a queued file that no longer exists kept the file; log:\n%s", logs.String())
	}
	// A name with a NUL byte fails to resolve on every system, and not as
	// "not found".
	queue = []string{filepath.Join(jobs, "bad\x00name.safetensors")}
	if !r.reads(path) {
		t.Fatalf("a queued path that cannot be resolved let the file go; log:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), "could not be resolved") {
		t.Fatalf("no line says why; log:\n%s", logs.String())
	}
}
