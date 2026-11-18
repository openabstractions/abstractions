package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	casapi "github.com/openabstractions/abstraction-cas/go/api"
	config "github.com/openabstractions/abstraction-config/go"
	configwire "github.com/openabstractions/abstraction-config/go/abstraction/config"
	archive "github.com/openabstractions/abstraction-download/go/archive"
	content "github.com/openabstractions/abstraction-storage/go/abstraction/storage/content"
	storageservice "github.com/openabstractions/abstraction-storage/go/service"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

func init() {
	// Test binaries use stand-in account settings and never read the real
	// administrator's account-archive setting.
	accountArchiveMachinePath = func() string { return "" }
}

func userSetting(t *testing.T, path, key string) (*configwire.Value, bool) {
	t.Helper()
	snapshot, err := config.ReadTypedUserStore(casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range snapshot.Entries {
		// A snapshot lists every catalogue key; only a stored value counts.
		if entry.Key == key && entry.Value != nil {
			return entry.Value, true
		}
	}
	return nil, false
}

func setUserSetting(t *testing.T, path, key, text string) {
	t.Helper()
	store := casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}
	snapshot, err := config.ReadTypedUserStore(store, path)
	if err != nil {
		t.Fatal(err)
	}
	change := configwire.Change{Key: key, Set: &configwire.Value{Kind: configwire.ValueKindText, Text: text}}
	if _, applied, err := config.ReplaceTypedUserStore(store, path, snapshot.Revision, []configwire.Change{change}); err != nil || !applied {
		t.Fatalf("set %s: applied=%v err=%v", key, applied, err)
	}
}

// B3: a 0.8 install's download-archive.json is read once at upgrade and its
// folder written into download.archive_folder; the file stays, and a
// setting the person already holds is never replaced.
func TestArchiveSettingImportsTheStateFileOnce(t *testing.T) {
	archive.UseState(filepath.Join(t.TempDir(), "setup"))
	t.Cleanup(func() { archive.UseState(""); archive.UseFolderSetting(nil) })
	folder := filepath.Join(t.TempDir(), "archive")
	if err := archive.SetFolder(context.Background(), folder); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	var lines []string
	report := func(err error) { lines = append(lines, err.Error()) }
	importArchiveSetting(casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, path, report)
	if value, ok := userSetting(t, path, archiveFolderKey); !ok || value == nil || value.Text != folder {
		t.Fatalf("imported setting = %+v ok=%v lines=%q", value, ok, lines)
	}
	if archive.Folder() != folder {
		t.Fatalf("the state file lost its folder: %q", archive.Folder())
	}
	other := filepath.Join(t.TempDir(), "chosen")
	setUserSetting(t, path, archiveFolderKey, other)
	importArchiveSetting(casapi.BoundedFileStore{MaxBytes: config.MaxUserFileBytes}, path, report)
	if value, _ := userSetting(t, path, archiveFolderKey); value == nil || value.Text != other {
		t.Fatalf("the person's setting was replaced: %+v", value)
	}
	if len(lines) != 1 {
		t.Fatalf("import lines = %q", lines)
	}
}

// The runtime reads the folder through its own config service. nas_store,
// when set, is ignored with one log line per start however often the
// setting is read again.
func TestArchiveSettingReadsTheConfigServiceAndLogsNASStoreOnce(t *testing.T) {
	options := runtimeFlags{stateDir: t.TempDir()}
	path := filepath.Join(t.TempDir(), "config.json")
	folder := filepath.Join(t.TempDir(), "archive")
	setUserSetting(t, path, archiveFolderKey, folder)
	setUserSetting(t, path, nasStoreKey, filepath.Join(t.TempDir(), "jobs"))
	serveRuntimeConfigFixture(t, &options, path)
	client, err := runtimeConfigClient(options)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1_800_000_000, 0)
	var lines []string
	setting := &archiveSetting{read: client.ReadTypedContext, report: func(err error) { lines = append(lines, err.Error()) }, now: func() time.Time { return clock }}
	for range 3 {
		got, ok := setting.get(t.Context())
		if !ok || got != folder {
			t.Fatalf("setting = %q ok=%v", got, ok)
		}
		clock = clock.Add(archiveSettingFor)
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "nas_store setting is ignored") {
		t.Fatalf("nas_store lines = %q", lines)
	}
	setting.read = func(context.Context, []string) (configwire.ReadResult, error) {
		return configwire.ReadResult{Outcome: configwire.ReadOutcomeUnavailable}, nil
	}
	if _, ok := setting.get(t.Context()); ok {
		t.Fatal("an unavailable setting answered a folder")
	}
}

func TestRuntimeResumesArchiveQueueOnceConfigServes(t *testing.T) {
	testRuntimeArchiveWriteBack(t, false)
}

func TestRuntimeInheritsAccountArchiveForWriteBack(t *testing.T) {
	testRuntimeArchiveWriteBack(t, true)
}

func testRuntimeArchiveWriteBack(t *testing.T, inherit bool) {
	t.Helper()
	if err := personfolders.Under(t.TempDir(), t.Setenv); err != nil {
		t.Fatal(err)
	}
	if !statusTransportProvesProgram(t) {
		t.Skip("Program proof unavailable on current platform")
	}
	options, _ := isolatedRuntime(t)
	state, err := archive.StateFor(options.stateDir)
	if err != nil {
		t.Fatal(err)
	}
	archive.UseFolderSetting(nil)
	archive.UseState(state)
	t.Cleanup(func() { archive.UseFolderSetting(nil); archive.UseState("") })
	// A test-sized volume: the outcome must not depend on the host's free space.
	t.Cleanup(archive.UseVolumeSpace(func(string) (int64, int64, error) { return 1 << 30, 2 << 30, nil }))
	if err := archive.SetFolder(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	// A persisted verified copy can outlive the projection of the person's
	// folder setting. Keep this recovery fixture entirely in the isolated state.
	const payload = "verified archive queue fixture"
	sha := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	pending := filepath.Join(state, "downloads", "archive-out", sha)
	writeStateFile(t, pending, payload)
	writeStateFile(t, pending+".bound", `{"bounds":[]}`)
	folder := filepath.Join(state, "chosen-archive")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	_, configPath := isolatedConfigStore(options.stateDir)
	accountPath := config.UserPath()
	if err := os.MkdirAll(filepath.Dir(accountPath), 0o700); err != nil {
		t.Fatal(err)
	}
	accountFolder := folder
	if !inherit {
		accountFolder = t.TempDir()
		setUserSetting(t, configPath, archiveFolderKey, folder)
	}
	setUserSetting(t, accountPath, archiveFolderKey, accountFolder)

	ctx, cancel := runtimeTestContext(t, t.Context())
	ready, serve, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var runErr error
	go func() {
		defer close(stopped)
		runErr = runRuntimeReady(ctx, options, func() error {
			close(ready)
			select {
			case <-serve:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	defer func() {
		cancel()
		select {
		case <-stopped:
			if runErr != nil && !errors.Is(runErr, context.Canceled) {
				t.Error(runErr)
			}
		case <-testWait(t):
			t.Error("runtime did not stop")
		}
	}()
	select {
	case <-ready:
	case <-stopped:
		t.Fatalf("runtime startup: %v", runErr)
	case <-time.After(runtimeWait):
		t.Fatal("runtime did not reach readiness")
	}
	if got, err := os.ReadFile(pending); err != nil || string(got) != payload {
		t.Fatalf("queued bytes changed before Config served: %q, %v", got, err)
	}
	close(serve)
	eventually(t, runtimeWait, "archive write-back after Config started", func() bool {
		_, err := os.Stat(pending)
		return errors.Is(err, os.ErrNotExist)
	})
	if got, err := os.ReadFile(filepath.Join(folder, "sha256", sha)); err != nil || string(got) != payload {
		t.Fatalf("current Config folder did not receive queued bytes: %q, %v", got, err)
	}
	if !inherit {
		if _, err := os.Lstat(filepath.Join(accountFolder, "sha256", sha)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the isolated archive did not override the account folder: %v", err)
		}
	}
	if inherit {
		if value, ok := userSetting(t, configPath, archiveFolderKey); ok {
			t.Fatalf("the inherited folder was persisted as an isolated setting: %+v", value)
		}
		data, err := os.ReadFile(filepath.Join(state, "download-archive.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "chosen-archive") {
			t.Fatal("the inherited folder was projected into isolated legacy state")
		}
	}
}

// B3: the inventory lists store download-archive from the archive's
// listing, and offline with no objects when the folder does not answer its
// probe within 3 s.
func TestArchiveInventoryListsTheStoreAndMarksItOfflineAfterThreeSeconds(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	listing := archive.Listing{Folder: `\\nas\share`, Files: []archive.File{
		{Path: "models/llama.gguf", Size: 1 << 30, Modified: time.Unix(1_800_000_000, 0).UnixNano(), SHA256: sha},
		{Path: "sha256/" + strings.Repeat("cd", 32), Size: 2 << 30},
		{Path: "notes/unhashed.bin", Size: 3 << 30},
	}}
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	answering := true
	a := &archiveInventory{folder: func() string { return `\\nas\share` }, listing: func() (archive.Listing, bool) { return listing, true },
		probe: func(string) bool {
			if answering {
				return true
			}
			<-block
			return true
		}}
	composed, err := storageservice.Compose(context.Background(), withArchiveSource(nil, a)(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	if len(composed.Stores) != 1 || composed.Stores[0].Name != archive.StoreName || len(composed.Stores[0].Errors) != 0 {
		t.Fatalf("stores = %+v", composed.Stores)
	}
	if len(composed.Objects) != 2 || composed.Objects[0].Object.Digest != "sha256:"+sha || composed.Objects[0].Object.Evidence != content.EvidenceHashed ||
		composed.Objects[1].Object.Evidence != content.EvidenceNamed {
		t.Fatalf("objects = %+v", composed.Objects)
	}
	answering = false
	start := time.Now()
	page, err := a.Snapshot("", storageservice.MaxInventoryPage)
	waited := time.Since(start)
	if err != nil || page.Outcome != content.SourcePageOutcomePage || !page.Complete || len(page.Objects) != 0 || len(page.Stores) != 1 {
		t.Fatalf("offline page = %+v err=%v", page, err)
	}
	if errs := page.Stores[0].Errors; len(errs) != 1 || errs[0].Detail != archiveOffline {
		t.Fatalf("offline store errors = %+v", errs)
	}
	if waited < archiveProbeBound || waited > archiveProbeBound+time.Second {
		t.Fatalf("the offline probe took %v, want about %v", waited, archiveProbeBound)
	}
	// A folder that did not answer is offline without another probe for a
	// minute.
	start = time.Now()
	if page, _ := a.Snapshot("", storageservice.MaxInventoryPage); len(page.Stores) != 1 || len(page.Stores[0].Errors) != 1 || time.Since(start) > 100*time.Millisecond {
		t.Fatalf("a silent folder was asked again: %+v after %v", page, time.Since(start))
	}
	none := &archiveInventory{folder: func() string { return "" }}
	if _, ok := none.source(); ok {
		t.Fatal("an archive with no folder is a source")
	}
}

// Each object is one digest under OA's content name; the share's file names
// stay in the archive, and a digest only the share's SHA256SUMS states is
// named, never hashed. Overlapping compositions page through their own
// frozen listing (security review).
func TestArchiveInventoryObjectsAndOverlappingPages(t *testing.T) {
	hexOf := func(i int) string { return fmt.Sprintf("%064x", i+1) }
	files := []archive.File{
		{Path: "private/client/a.gguf", Size: 10, SHA256: hexOf(0)},
		{Path: "sha256/" + hexOf(0), Size: 10},
		{Path: "stated/b.gguf", Size: 20, SHA256: hexOf(1), Stated: true},
	}
	for i := 2; i < 602; i++ {
		files = append(files, archive.File{Path: fmt.Sprintf("m/%d.gguf", i), Size: 1, SHA256: hexOf(i)})
	}
	a := &archiveInventory{folder: func() string { return `\nas\share` }, probe: func(string) bool { return true },
		listing: func() (archive.Listing, bool) { return archive.Listing{Files: files}, true }}
	objects, truncated := archiveObjects(a.listing())
	if truncated || len(objects) != 602 {
		t.Fatalf("objects=%d truncated=%v", len(objects), truncated)
	}
	for _, o := range objects {
		if !strings.HasPrefix(o.Object.Locator, "sha256/") || strings.Contains(o.Object.Locator, "private") {
			t.Fatalf("locator %q", o.Object.Locator)
		}
		switch o.Object.Digest {
		case "sha256:" + hexOf(0):
			if o.Object.Evidence != content.EvidenceHashed {
				t.Fatalf("hashed digest reads %v", o.Object.Evidence)
			}
		case "sha256:" + hexOf(1):
			if o.Object.Evidence != content.EvidenceNamed {
				t.Fatalf("stated digest reads %v", o.Object.Evidence)
			}
		}
	}
	first, _ := a.Snapshot("", 256)
	second, _ := a.Snapshot("", 256)
	for range 3 {
		var err error
		if first.Continuation != "" {
			if first, err = a.Snapshot(first.Continuation, 256); err != nil || first.Outcome != content.SourcePageOutcomePage {
				t.Fatalf("first composition: %+v %v", first.Outcome, err)
			}
		}
		if second.Continuation != "" {
			if second, err = a.Snapshot(second.Continuation, 256); err != nil || second.Outcome != content.SourcePageOutcomePage {
				t.Fatalf("second composition: %+v %v", second.Outcome, err)
			}
		}
	}
	if !first.Complete || !second.Complete {
		t.Fatal("an overlapping composition did not finish")
	}
	var many []archive.File
	for i := range archiveObjectLimit + 5 {
		many = append(many, archive.File{Path: fmt.Sprintf("m/%d", i), Size: 1, SHA256: hexOf(i)})
	}
	if objects, truncated := archiveObjects(archive.Listing{Files: many}, true); !truncated || len(objects) != archiveObjectLimit {
		t.Fatalf("a large archive listed %d objects, truncated=%v", len(objects), truncated)
	}
}

// A reading of the archive setting follows its caller's deadline. A stalled
// Config read answers a short deadline when that passes, the reading itself
// carries no budget of its own, and a caller that waits longer gets its
// answer.
func TestArchiveSettingReadFollowsTheCallersDeadline(t *testing.T) {
	folder := filepath.Join(t.TempDir(), "archive")
	answer := make(chan struct{})
	readings := make(chan context.Context, 1)
	setting := &archiveSetting{now: time.Now, life: t.Context(), read: func(ctx context.Context, _ []string) (configwire.ReadResult, error) {
		readings <- ctx
		<-answer
		return configwire.ReadResult{Outcome: configwire.ReadOutcomeRead, Entries: []configwire.Entry{
			{Key: archiveFolderKey, Value: &configwire.Value{Kind: configwire.ValueKindText, Text: folder}},
		}}, nil
	}}
	short, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, ok := setting.get(short); ok {
		t.Fatal("a stalled reading answered a folder")
	}
	if waited := time.Since(started); waited >= archiveSettingFor {
		t.Fatalf("the caller waited %v for a 50ms deadline", waited)
	}
	if _, bounded := (<-readings).Deadline(); bounded {
		t.Fatal("the reading has a deadline of its own")
	}
	close(answer)
	if got, ok := setting.fresh(t.Context()); !ok || got != folder {
		t.Fatalf("the waiting caller read %q ok=%v", got, ok)
	}
}

// A failed first reading leaves the archive workers waiting for an event,
// with no retry timer. The next reading that answers, here a model
// admission's fresh read, starts them within the runtime's lifetime.
func TestArchiveWorkersStartWhenAnotherReadingAnswers(t *testing.T) {
	archive.UseState(filepath.Join(t.TempDir(), "state"))
	t.Cleanup(func() { archive.UseState("") })
	folder := filepath.Join(t.TempDir(), "archive")
	reads := make(chan int, 4)
	var count int
	// A fixed clock keeps each answer for the whole test: the only readings
	// are the workers' first and the admission's fresh one.
	at := time.Now()
	setting := &archiveSetting{now: func() time.Time { return at }, life: t.Context(), read: func(context.Context, []string) (configwire.ReadResult, error) {
		count++
		reads <- count
		if count == 1 {
			return configwire.ReadResult{}, errors.New("the store is held by another reader")
		}
		return configwire.ReadResult{Outcome: configwire.ReadOutcomeRead, Entries: []configwire.Entry{
			{Key: archiveFolderKey, Value: &configwire.Value{Kind: configwire.ValueKindText, Text: folder}},
		}}, nil
	}}
	started := make(chan struct{})
	saved := archiveWorkersStarted
	archiveWorkersStarted = func() { close(started) }
	t.Cleanup(func() { archiveWorkersStarted = saved })
	never := make(chan struct{})
	stop := setting.startWorkers(t.Context(), func() <-chan struct{} { return never }, nil)
	defer stop()
	if first := <-reads; first != 1 {
		t.Fatalf("the first reading was %d", first)
	}
	// The read has returned its error, but the reading ends when it records
	// the answer. A fresh reading started before then would join it. get
	// waits for that reading or answers its kept failure.
	if _, ok := setting.get(t.Context()); ok {
		t.Fatal("the failed first reading answered a folder")
	}
	failed := time.Now()
	if got, ok := setting.fresh(t.Context()); !ok || got != folder {
		t.Fatalf("the second reading answered %q ok=%v", got, ok)
	}
	select {
	case <-started:
	case <-t.Context().Done():
		t.Fatal("the workers did not start after a reading answered")
	}
	if waited := time.Since(failed); waited >= archiveSettingFor {
		t.Fatalf("the workers started %v after the failed reading, as a timer would", waited)
	}
	if len(reads) != 1 {
		t.Fatalf("the workers read the setting %d more times", len(reads)-1)
	}
}
